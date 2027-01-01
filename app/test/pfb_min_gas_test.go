package app_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/random"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/stretchr/testify/require"
)

// stateGasMargin covers the small differences in gas use between the stages that
// process a tx, because each stage reads slightly different state.
const stateGasMargin = 2_000

// TestPFBAtMinGasPaysForItsBlobs asserts that a PayForBlobs tx that passes the
// ante handler has enough gas left to pay for its blobs. It finds the lowest gas
// limit at which the proposer keeps the tx, then checks that the mempool also
// keeps it and that it succeeds in a block, with a small margin.
func TestPFBAtMinGasPaysForItsBlobs(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	info := queryAccountInfo(testApp, accounts, kr)[0]
	height := testApp.LastBlockHeight() + 1
	blockTime := time.Now()

	namespace, err := share.NewV0Namespace(bytes.Repeat([]byte{1}, share.NamespaceVersionZeroIDSize))
	require.NoError(t, err)
	blobs := blobfactory.ManyBlobs(random.New(), []share.Namespace{namespace}, []int{100_000})
	buildTx := func(gasLimit uint64) []byte {
		signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[0], info.AccountNum, info.Sequence))
		require.NoError(t, err)
		fee := uint64(float64(gasLimit)*appconsts.DefaultMinGasPrice) + 1
		txBytes, _, err := signer.CreatePayForBlobs(accounts[0], blobs, user.SetGasLimit(gasLimit), user.SetFee(fee))
		require.NoError(t, err)
		return txBytes
	}
	prepare := func(gasLimit uint64) *abci.ResponsePrepareProposal {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs: [][]byte{buildTx(gasLimit)}, Height: height, Time: blockTime,
		})
		require.NoError(t, err)
		return resp
	}

	lo, hi := uint64(800_000), uint64(2_000_000)
	require.Empty(t, prepare(lo).Txs)
	require.Len(t, prepare(hi).Txs, 1)
	for hi-lo > 1 {
		if mid := (lo + hi) / 2; len(prepare(mid).Txs) == 1 {
			hi = mid
		} else {
			lo = mid
		}
	}

	check, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: buildTx(hi - 1), Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Contains(t, check.Log, "not enough gas to pay for blobs")
	check, err = testApp.CheckTx(&abci.RequestCheckTx{Tx: buildTx(hi + stateGasMargin), Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, check.Code, check.Log)

	block := prepare(hi + stateGasMargin)
	processed, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
		Txs: block.Txs, Height: height, Time: blockTime, DataRootHash: block.DataRootHash, SquareSize: block.SquareSize,
	})
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processed.Status)

	// celestia-core delivers the tx without its blobs.
	blobTx, isBlobTx, err := tx.UnmarshalBlobTx(block.Txs[0])
	require.NoError(t, err)
	require.True(t, isBlobTx)
	finalized, err := testApp.FinalizeBlock(&abci.RequestFinalizeBlock{Txs: [][]byte{blobTx.Tx}, Height: height, Time: blockTime})
	require.NoError(t, err)
	require.Len(t, finalized.TxResults, 1)
	require.Equal(t, abci.CodeTypeOK, finalized.TxResults[0].Code, finalized.TxResults[0].Log)
}
