package app_test

import (
	"math/rand"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestCheckTxExecutionGroup checks that CheckTx reports the execution group of
// a tx in the order a block runs them: sdk txs, then blob txs, then
// PayForFibre txs. The mempool reaps a signer's txs only in that order.
func TestCheckTxExecutionGroup(t *testing.T) {
	const (
		wantSDKGroup         uint32 = 0
		wantBlobGroup        uint32 = 1
		wantPayForFibreGroup uint32 = 2
	)
	const gasLimit = 200_000

	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	commitBlock(t, testApp)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)

	checkTx := func(t *testing.T, rawTx []byte) *abci.ResponseCheckTx {
		t.Helper()
		res, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: rawTx, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, res.Code, res.Log)
		return res
	}

	t.Run("an sdk tx", func(t *testing.T) {
		addr := testfactory.GetAddress(kr, accounts[0])
		msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
		rawTx, _, err := newSigner(0).CreateTx([]sdk.Msg{msg}, user.SetGasLimit(gasLimit), user.SetFee(gasLimit))
		require.NoError(t, err)

		require.Equal(t, wantSDKGroup, checkTx(t, rawTx).ExecutionGroup)
	})

	t.Run("a blob tx", func(t *testing.T) {
		blobs := blobfactory.ManyRandBlobs(rand.New(rand.NewSource(1)), 1000)
		rawTx, _, err := newSigner(1).CreatePayForBlobs(accounts[1], blobs, user.SetGasLimit(gasLimit), user.SetFee(gasLimit))
		require.NoError(t, err)

		require.Equal(t, wantBlobGroup, checkTx(t, rawTx).ExecutionGroup)
	})

	t.Run("a PayForFibre tx", func(t *testing.T) {
		seedFibreEscrow(t, testApp, testfactory.GetAddress(kr, accounts[2]), 1_000_000)
		rawTx := newSignedPayForFibreTx(t, newSigner(2), accounts[2], true)

		require.Equal(t, wantPayForFibreGroup, checkTx(t, rawTx).ExecutionGroup)
	})
}

// TestReapFollowsExecutionGroups drives the app with a real CAT pool. One
// account sends a blob tx and a PayForFibre tx with consecutive sequences. A
// block runs blob txs before PayForFibre txs, so the pool may only reap both
// if the blob tx has the lower sequence. Every tx it reaps must then make it
// into the proposal.
func TestReapFollowsExecutionGroups(t *testing.T) {
	const gasLimit = 200_000

	// newTxs returns a blob tx and a PayForFibre tx of the harness account,
	// signed with the given sequences.
	newTxs := func(t *testing.T, h *recheckHarness, blobSequence, payForFibreSequence uint64) (blobTx, payForFibreTx []byte) {
		t.Helper()
		account := h.names[0]
		seedFibreEscrow(t, h.app, h.addrs[0], 1_000_000)

		require.NoError(t, h.signer.SetSequence(account, blobSequence))
		blobs := blobfactory.ManyRandBlobs(rand.New(rand.NewSource(1)), 1000)
		blobTx, _, err := h.signer.CreatePayForBlobs(account, blobs, user.SetGasLimit(gasLimit), user.SetFee(gasLimit))
		require.NoError(t, err)

		require.NoError(t, h.signer.SetSequence(account, payForFibreSequence))
		payForFibreTx = newSignedPayForFibreTx(t, h.signer, account, true)
		return blobTx, payForFibreTx
	}

	reapAndPropose := func(t *testing.T, h *recheckHarness) (reapedTxs, proposedTxs [][]byte) {
		t.Helper()
		for _, tx := range h.pool.ReapMaxBytesMaxGas(-1, -1) {
			reapedTxs = append(reapedTxs, tx.Tx)
		}
		proposal, err := h.app.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    reapedTxs,
			Height: h.app.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		return reapedTxs, proposal.Txs
	}

	t.Run("a PayForFibre tx that follows a blob tx is reaped with it", func(t *testing.T) {
		h := newRecheckHarness(t, 1, true)
		sequence := queryAccountInfo(h.app, h.names, h.signer.Keyring())[0].Sequence
		blobTx, payForFibreTx := newTxs(t, h, sequence, sequence+1)
		require.NoError(t, h.addTx(blobTx))
		require.NoError(t, h.addTx(payForFibreTx))

		reapedTxs, proposedTxs := reapAndPropose(t, h)
		require.Equal(t, [][]byte{blobTx, payForFibreTx}, reapedTxs)
		require.Equal(t, reapedTxs, proposedTxs)
	})

	t.Run("a blob tx that follows a PayForFibre tx waits for the next block", func(t *testing.T) {
		h := newRecheckHarness(t, 1, true)
		sequence := queryAccountInfo(h.app, h.names, h.signer.Keyring())[0].Sequence
		blobTx, payForFibreTx := newTxs(t, h, sequence+1, sequence)
		require.NoError(t, h.addTx(payForFibreTx))
		require.NoError(t, h.addTx(blobTx))

		reapedTxs, proposedTxs := reapAndPropose(t, h)
		require.Equal(t, [][]byte{payForFibreTx}, reapedTxs)
		require.Equal(t, reapedTxs, proposedTxs)

		// Once the PayForFibre tx is committed, the blob tx is reaped.
		require.NoError(t, h.commit(nil, proposedTxs...))
		reapedTxs, proposedTxs = reapAndPropose(t, h)
		require.Equal(t, [][]byte{blobTx}, reapedTxs)
		require.Equal(t, reapedTxs, proposedTxs)
	})
}
