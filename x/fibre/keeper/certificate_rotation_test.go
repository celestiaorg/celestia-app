package keeper_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	core "github.com/cometbft/cometbft/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// Compare Fibre's historical lookup with the set Comet builds from ABCI
// updates. In particular, staking must substitute the pending key at H+1
// so a promise for H+2 sees the new key even before the rotation completes.
func TestCertificateValidatorSetAcrossRotation(t *testing.T) {
	rotating := genesis.NewDefaultValidator("rotating")
	other := genesis.NewDefaultValidator("other")
	other.Stake = rotating.Stake * 3 / 4 // Require both signatures, rotating first.
	g := genesis.NewDefaultGenesis().WithChainID(testutil.ChainID).WithValidators(rotating, other)
	g.ConsensusParams.Validator.PubKeyTypes = []string{ed25519.KeyType, mldsa65.KeyType}
	doc, err := g.Export()
	require.NoError(t, err)
	a := testutil.NewTestApp()
	init, err := a.InitChain(&abci.RequestInitChain{
		Time: doc.GenesisTime, ChainId: doc.ChainID, ConsensusParams: g.ConsensusParams, AppStateBytes: doc.AppState,
	})
	require.NoError(t, err)
	vals, err := core.PB2TM.ValidatorUpdates(init.Validators)
	require.NoError(t, err)
	comet := core.NewValidatorSet(vals)
	commit := func(txs ...[]byte) *abci.ResponseFinalizeBlock {
		t.Helper()
		h := a.LastBlockHeight() + 1
		res, err := a.FinalizeBlock(&abci.RequestFinalizeBlock{
			Height: h, Time: doc.GenesisTime.Add(time.Duration(h) * time.Second), Txs: txs,
		})
		require.NoError(t, err)
		_, err = a.Commit()
		require.NoError(t, err)
		return res
	}
	commit()

	newKey, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	pub, err := cryptocodec.FromCmtPubKeyInterface(newKey.PubKey())
	require.NoError(t, err)
	addr := testfactory.GetAddress(g.Keyring(), rotating.Name)
	msg, err := stakingtypes.NewMsgRotateConsPubKey(sdk.ValAddress(addr).String(), pub)
	require.NoError(t, err)
	acc := testutil.DirectQueryAccount(a, addr)
	signer, err := user.NewSigner(g.Keyring(), g.EncodingConfig().TxConfig, doc.ChainID,
		user.NewAccount(rotating.Name, acc.GetAccountNumber(), acc.GetSequence()))
	require.NoError(t, err)
	tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(500_000), user.SetFee(50_000))
	require.NoError(t, err)
	res := commit(tx)
	require.Len(t, res.TxResults, 1)
	require.Zero(t, res.TxResults[0].Code, res.TxResults[0].Log)
	h := a.LastBlockHeight()
	updates, err := core.PB2TM.ValidatorUpdates(res.ValidatorUpdates)
	require.NoError(t, err)

	payer := secp256k1.GenPrivKey()
	pff := blobfactory.NewMsgPayForFibre(t, payer.PubKey().(*secp256k1.PubKey), doc.ChainID)
	for p := h + 1; p <= h+4; p++ {
		if p == h+2 {
			require.NoError(t, comet.UpdateWithChangeSet(updates))
		}
		ctx := a.NewUncachedContext(false, cmtproto.Header{Height: p - 1}).WithConsensusParams(*g.ConsensusParams)
		got, err := a.FibreKeeper.CertificateValidators(ctx, p)
		require.NoError(t, err)
		require.Len(t, got, len(comet.Validators))
		for i, want := range comet.Validators {
			require.True(t, want.PubKey.Equals(got[i].PubKey), "promise %d, index %d", p, i)
			// Fibre weights are in utia. Comet reports whole consensus power units.
			require.Equal(t, sdk.TokensFromConsensusPower(want.VotingPower, sdk.DefaultPowerReduction).Int64(), got[i].VotingPower)
		}
		pff.PaymentPromise.Height = p
		var promise fibre.PaymentPromise
		require.NoError(t, promise.FromProto(&pff.PaymentPromise))
		signBytes, err := promise.SignBytes()
		require.NoError(t, err)
		pff.PaymentPromise.Signature, err = payer.Sign(signBytes)
		require.NoError(t, err)
		valid, invalid := crypto.PrivKey(newKey), rotating.ConsensusKey
		if p == h+1 {
			valid, invalid = invalid, valid
		}
		validSig, err := valid.Sign(signBytes)
		require.NoError(t, err)
		invalidSig, err := invalid.Sign(signBytes)
		require.NoError(t, err)
		otherSig, err := other.ConsensusKey.Sign(signBytes)
		require.NoError(t, err)
		pff.ValidatorSignatures = [][]byte{validSig, otherSig}
		require.NoError(t, a.FibreKeeper.ValidatePayForFibreSignatures(ctx, pff))
		pff.ValidatorSignatures[0] = invalidSig
		require.Error(t, a.FibreKeeper.ValidatePayForFibreSignatures(ctx, pff))
		commit()
	}
}
