package app_test

import (
	"context"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	pqaccounttypes "github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	kmultisig "github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	"github.com/cosmos/cosmos-sdk/crypto/types/multisig"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	"github.com/stretchr/testify/require"
)

// TestMlDsa65Activation sends ML-DSA-65-signed txs through FinalizeBlock.
// While x/pqaccount has ML-DSA-65 keys disabled, they fail. Once governance
// enables them, a tx signed by an ML-DSA-65 key and a tx signed by a hybrid
// multisig with an ML-DSA-65 member both succeed, the ML-DSA-65 signature
// verification is charged, and simulation does not underestimate the gas.
func TestMlDsa65Activation(t *testing.T) {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	txConfig := testApp.GetTxConfig()

	mlDsaPriv, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	secpPriv := secp256k1.GenPrivKey()
	hybridPub := kmultisig.NewLegacyAminoPubKey(2, []cryptotypes.PubKey{secpPriv.PubKey(), mlDsaPriv.PubKey()})

	single := mlDsaSigner{
		pub:   mlDsaPriv.PubKey(),
		privs: []cryptotypes.PrivKey{&mlDsaPriv},
	}
	hybrid := mlDsaSigner{
		pub:   hybridPub,
		privs: []cryptotypes.PrivKey{secpPriv, &mlDsaPriv},
	}

	execBlock(t, testApp, func(ctx sdk.Context) {
		for _, s := range []*mlDsaSigner{&single, &hybrid} {
			addr := sdk.AccAddress(s.pub.Address())
			coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 100_000_000))
			require.NoError(t, testApp.BankKeeper.MintCoins(ctx, minttypes.ModuleName, coins))
			require.NoError(t, testApp.BankKeeper.SendCoinsFromModuleToAccount(ctx, minttypes.ModuleName, addr, coins))
			s.accNum = testApp.AccountKeeper.GetAccount(ctx, addr).GetAccountNumber()
		}
	})

	deliver := func(t *testing.T, s *mlDsaSigner) *abci.ExecTxResult {
		t.Helper()
		txBytes := s.signedSend(t, txConfig)
		height := testApp.LastBlockHeight() + 1
		resp, err := testApp.FinalizeBlock(testutil.WithBlockHash(&abci.RequestFinalizeBlock{
			Height:             height,
			Time:               testutil.GenesisTime.Add(time.Duration(height) * time.Second),
			NextValidatorsHash: nextValidatorsHash(t, testApp),
			Txs:                [][]byte{txBytes},
		}))
		require.NoError(t, err)
		_, err = testApp.Commit()
		require.NoError(t, err)
		require.Len(t, resp.TxResults, 1)
		return resp.TxResults[0]
	}

	// Disabled: the gate rejects both.
	for _, s := range []*mlDsaSigner{&single, &hybrid} {
		res := deliver(t, s)
		require.NotEqual(t, abci.CodeTypeOK, res.Code)
		require.Contains(t, res.Log, "ML-DSA-65 keys are disabled")
	}

	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	execBlock(t, testApp, func(ctx sdk.Context) {
		_, err := testApp.PqAccountKeeper.UpdateParams(ctx, &pqaccounttypes.MsgUpdateParams{Authority: gov, Params: pqaccounttypes.Params{MlDsa65Enabled: true}})
		require.NoError(t, err)
	})

	for name, s := range map[string]*mlDsaSigner{"single": &single, "hybrid multisig": &hybrid} {
		t.Run(name, func(t *testing.T) {
			// Simulate with empty signatures, as a wallet does before signing.
			gasInfo, _, err := testApp.Simulate(s.unsignedSend(t, txConfig))
			require.NoError(t, err)

			res := deliver(t, s)
			require.Equal(t, abci.CodeTypeOK, res.Code, res.Log)
			require.GreaterOrEqual(t, gasInfo.GasUsed, uint64(res.GasUsed), "simulation underestimates the gas")
			s.seq++

			// The first tx also stored the account's pubkey, so measure
			// against a second one.
			res = deliver(t, s)
			require.Equal(t, abci.CodeTypeOK, res.Code, res.Log)
			s.seq++

			// Raising the ML-DSA-65 verify cost by extra raises the gas used
			// by extra: each tx has one ML-DSA-65 signature.
			ctx := uncachedContext(testApp)
			params := testApp.AccountKeeper.GetParams(ctx)
			const extra = 10_000
			execBlock(t, testApp, func(ctx sdk.Context) {
				p := params
				p.SigVerifyCostMlDsa65 += extra
				require.NoError(t, testApp.AccountKeeper.Params.Set(ctx, p))
			})
			res2 := deliver(t, s)
			require.Equal(t, abci.CodeTypeOK, res2.Code, res2.Log)
			// Store reads of the changed balances can differ by a few gas.
			require.InDelta(t, res.GasUsed+extra, res2.GasUsed, 100)
			s.seq++
			execBlock(t, testApp, func(ctx sdk.Context) {
				require.NoError(t, testApp.AccountKeeper.Params.Set(ctx, params))
			})
		})
	}
}

// mlDsaSigner signs bank sends from the account of pub. For a multisig pub,
// privs are its members in order and all of them sign.
type mlDsaSigner struct {
	pub    cryptotypes.PubKey
	privs  []cryptotypes.PrivKey
	accNum uint64
	seq    uint64
}

func (s *mlDsaSigner) builder(t *testing.T, txConfig client.TxConfig) client.TxBuilder {
	t.Helper()
	addr := sdk.AccAddress(s.pub.Address())
	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))))
	builder.SetGasLimit(2_000_000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 2_000_000)))
	return builder
}

// sigData returns the signature data of s with the given member signatures.
func (s *mlDsaSigner) sigData(t *testing.T, sigs [][]byte) signing.SignatureData {
	t.Helper()
	members := make([]signing.SignatureV2, len(s.privs))
	for i, priv := range s.privs {
		members[i] = signing.SignatureV2{
			PubKey: priv.PubKey(),
			Data:   &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT, Signature: sigs[i]},
		}
	}
	multiPub, ok := s.pub.(*kmultisig.LegacyAminoPubKey)
	if !ok {
		return members[0].Data
	}
	data := multisig.NewMultisig(len(s.privs))
	for _, m := range members {
		require.NoError(t, multisig.AddSignatureV2(data, m, multiPub.GetPubKeys()))
	}
	return data
}

func (s *mlDsaSigner) setSigs(t *testing.T, builder client.TxBuilder, sigs [][]byte) {
	t.Helper()
	require.NoError(t, builder.SetSignatures(signing.SignatureV2{PubKey: s.pub, Data: s.sigData(t, sigs), Sequence: s.seq}))
}

func (s *mlDsaSigner) unsignedSend(t *testing.T, txConfig client.TxConfig) []byte {
	t.Helper()
	builder := s.builder(t, txConfig)
	s.setSigs(t, builder, make([][]byte, len(s.privs)))
	bz, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return bz
}

func (s *mlDsaSigner) signedSend(t *testing.T, txConfig client.TxConfig) []byte {
	t.Helper()
	builder := s.builder(t, txConfig)
	// The signer infos are part of the sign bytes, so set them first.
	s.setSigs(t, builder, make([][]byte, len(s.privs)))
	signerData := authsigning.SignerData{
		Address:       sdk.AccAddress(s.pub.Address()).String(),
		ChainID:       testutil.ChainID,
		AccountNumber: s.accNum,
		Sequence:      s.seq,
		PubKey:        s.pub,
	}
	sigs := make([][]byte, len(s.privs))
	for i, priv := range s.privs {
		sig, err := clienttx.SignWithPrivKey(context.Background(), signing.SignMode_SIGN_MODE_DIRECT, signerData, builder, priv, txConfig, s.seq)
		require.NoError(t, err)
		sigs[i] = sig.Data.(*signing.SingleSignatureData).Signature
	}
	s.setSigs(t, builder, sigs)
	bz, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return bz
}
