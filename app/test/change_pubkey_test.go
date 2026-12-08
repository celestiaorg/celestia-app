package app_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	clienttx "github.com/cosmos/cosmos-sdk/client/tx"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// genesisSenderKey is the key of the funded account in
// testutil.GenesisStateWithSingleValidator.
func genesisSenderKey() *secp256k1.PrivKey {
	return secp256k1.GenPrivKeyFromSecret([]byte("09876543210987654321098765432109"))
}

// setupKeyRotationApp returns a test app running appVersion.
func setupKeyRotationApp(t *testing.T, appVersion uint64) *app.App {
	t.Helper()
	cparams := app.DefaultConsensusParams()
	cparams.Version = &cmtproto.VersionParams{App: appVersion}
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(cparams)
	return testApp
}

// signedTxWithKey returns a tx with msgs, signed by priv in direct mode for
// the account at addr. priv need not be the key addr derives from.
func signedTxWithKey(t *testing.T, testApp *app.App, priv cryptotypes.PrivKey, addr sdk.AccAddress, msgs ...sdk.Msg) []byte {
	t.Helper()
	acc := committedAccount(testApp, addr)
	require.NotNil(t, acc)
	txConfig := encoding.MakeConfig(app.ModuleEncodingRegisters...).TxConfig

	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(msgs...))
	builder.SetGasLimit(200_000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 200_000)))
	sig := signing.SignatureV2{
		PubKey:   priv.PubKey(),
		Data:     &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT},
		Sequence: acc.GetSequence(),
	}
	require.NoError(t, builder.SetSignatures(sig))
	signerData := authsigning.SignerData{
		Address:       addr.String(),
		ChainID:       testutil.ChainID,
		AccountNumber: acc.GetAccountNumber(),
		Sequence:      acc.GetSequence(),
		PubKey:        priv.PubKey(),
	}
	sig, err := clienttx.SignWithPrivKey(t.Context(), signing.SignMode_SIGN_MODE_DIRECT, signerData, builder, priv, txConfig, acc.GetSequence())
	require.NoError(t, err)
	require.NoError(t, builder.SetSignatures(sig))

	txBytes, err := txConfig.TxEncoder()(builder.GetTx())
	require.NoError(t, err)
	return txBytes
}

// changePubKeyMsg returns a MsgChangePubKey moving the account at addr to
// newPriv's key, with the proof of possession signed by newPriv.
func changePubKeyMsg(t *testing.T, testApp *app.App, addr sdk.AccAddress, newPriv cryptotypes.PrivKey) *authtypes.MsgChangePubKey {
	t.Helper()
	acc := committedAccount(testApp, addr)
	pop, err := newPriv.Sign(authtypes.ChangePubKeySignBytes(testutil.ChainID, acc.GetAccountNumber(), addr, newPriv.PubKey()))
	require.NoError(t, err)
	msg, err := authtypes.NewMsgChangePubKey(addr.String(), newPriv.PubKey(), pop)
	require.NoError(t, err)
	return msg
}

// committedAccount returns the account at addr in the last committed state.
func committedAccount(testApp *app.App, addr sdk.AccAddress) sdk.AccountI {
	return testApp.AccountKeeper.GetAccount(testApp.NewUncachedContext(false, cmtproto.Header{}), addr)
}

func sendMsg(from sdk.AccAddress) sdk.Msg {
	to := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
	return banktypes.NewMsgSend(from, to, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
}

func TestChangePubKey(t *testing.T) {
	for name, newPriv := range map[string]cryptotypes.PrivKey{
		"secp256k1": secp256k1.GenPrivKey(),
		"ed25519":   ed25519.GenPrivKey(),
	} {
		t.Run(name, func(t *testing.T) {
			testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion)
			oldPriv := genesisSenderKey()
			addr := sdk.AccAddress(oldPriv.PubKey().Address())

			resp := commitBlock(t, testApp, signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, newPriv)))
			require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)
			require.True(t, newPriv.PubKey().Equals(committedAccount(testApp, addr).GetPubKey()))

			// The old key no longer signs for the account.
			oldTx := signedTxWithKey(t, testApp, oldPriv, addr, sendMsg(addr))
			checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: oldTx})
			require.NoError(t, err)
			require.Equal(t, sdkerrors.ErrUnauthorized.ABCICode(), checkResp.Code, checkResp.Log)
			resp = commitBlock(t, testApp, oldTx)
			require.Equal(t, sdkerrors.ErrUnauthorized.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)

			// The new key does, and CheckTx reports the account, not the
			// address of the new key, to the mempool.
			newTx := signedTxWithKey(t, testApp, newPriv, addr, sendMsg(addr))
			checkResp, err = testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: newTx})
			require.NoError(t, err)
			require.Equal(t, abci.CodeTypeOK, checkResp.Code, checkResp.Log)
			require.Equal(t, addr.Bytes(), checkResp.Address)
			seq := committedAccount(testApp, addr).GetSequence()
			require.Equal(t, seq, checkResp.Sequence)
			resp = commitBlock(t, testApp, newTx)
			require.Equal(t, abci.CodeTypeOK, resp.TxResults[0].Code, resp.TxResults[0].Log)
			require.Equal(t, seq+1, committedAccount(testApp, addr).GetSequence())

			// The exported auth genesis, which holds the changed account,
			// passes validation.
			authGenesis := testApp.AccountKeeper.ExportGenesis(testApp.NewUncachedContext(false, cmtproto.Header{}))
			require.NoError(t, authtypes.ValidateGenesis(*authGenesis))
		})
	}
}

func TestChangePubKeyRejectedBeforeKeyRotationAppVersion(t *testing.T) {
	testApp := setupKeyRotationApp(t, appconsts.KeyRotationAppVersion-1)
	oldPriv := genesisSenderKey()
	addr := sdk.AccAddress(oldPriv.PubKey().Address())
	txBytes := signedTxWithKey(t, testApp, oldPriv, addr, changePubKeyMsg(t, testApp, addr, secp256k1.GenPrivKey()))

	checkResp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: txBytes})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), checkResp.Code, checkResp.Log)

	resp := commitBlock(t, testApp, txBytes)
	require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), resp.TxResults[0].Code, resp.TxResults[0].Log)
	require.True(t, oldPriv.PubKey().Equals(committedAccount(testApp, addr).GetPubKey()))
}
