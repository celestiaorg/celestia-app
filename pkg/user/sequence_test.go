package user_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/app/grpc/tx"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/testnode"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/mempool/cat"
	"github.com/cometbft/cometbft/rpc/core"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	sdktx "github.com/cosmos/cosmos-sdk/types/tx"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	bank "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// scriptedNode records the sequence and bytes of every tx it receives and answers with a per-test script.
type scriptedNode struct {
	authtypes.UnimplementedQueryServer
	committed atomic.Uint64 // account sequence in committed state
	queries   atomic.Int32
	mu        sync.Mutex
	decoder   sdk.TxDecoder
	seqs      []uint64
	txs       [][]byte
	// answer returns the response for the n-th broadcast, signed at seq, or nil for a tx still in the mempool.
	answer func(n int, seq uint64) *sdk.TxResponse
}

func (s *scriptedNode) broadcast(_ context.Context, req *sdktx.BroadcastTxRequest) (*sdktx.BroadcastTxResponse, error) {
	decoded, err := s.decoder(req.TxBytes)
	if err != nil {
		return nil, err
	}
	sigs, err := decoded.(authsigning.Tx).GetSignaturesV2()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seqs = append(s.seqs, sigs[0].Sequence)
	s.txs = append(s.txs, req.TxBytes)
	resp := s.answer(len(s.txs)-1, sigs[0].Sequence)
	if resp == nil {
		return nil, status.Error(codes.Unknown, cat.ErrTxInMempool.Error())
	}
	return &sdktx.BroadcastTxResponse{TxResponse: resp}, nil
}

func (s *scriptedNode) Account(context.Context, *authtypes.QueryAccountRequest) (*authtypes.QueryAccountResponse, error) {
	s.queries.Add(1)
	account, err := codectypes.NewAnyWithValue(&authtypes.BaseAccount{Sequence: s.committed.Load()})
	return &authtypes.QueryAccountResponse{Account: account}, err
}

// distinctAt returns the number of different txs received at sequence seq.
func (s *scriptedNode) distinctAt(seq uint64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	distinct := map[string]struct{}{}
	for i, got := range s.seqs {
		if got == seq {
			distinct[string(s.txs[i])] = struct{}{}
		}
	}
	return len(distinct)
}

func accepted(seq uint64) *sdk.TxResponse {
	return &sdk.TxResponse{TxHash: fmt.Sprintf("TX%d", seq), Code: abci.CodeTypeOK}
}

func sequenceLog(expected, got uint64) string {
	return fmt.Sprintf("account sequence mismatch, expected %d, got %d: incorrect account sequence", expected, got)
}

func mismatch(expected, got uint64) *sdk.TxResponse {
	return &sdk.TxResponse{Code: sdkerrors.ErrWrongSequence.ABCICode(), Codespace: sdkerrors.RootCodespace, RawLog: sequenceLog(expected, got)}
}

func timedOut() *sdk.TxResponse {
	return &sdk.TxResponse{Code: sdkerrors.ErrTxTimeoutHeight.ABCICode(), Codespace: sdkerrors.RootCodespace, RawLog: "tx timeout height"}
}

func setupScriptedNode(t *testing.T, statuses map[string][]*tx.TxStatusResponse, answer func(n int, seq uint64) *sdk.TxResponse, opts ...user.Option) (*scriptedNode, *user.TxClient, []sdk.Msg) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	node := &scriptedNode{decoder: enc.TxConfig.TxDecoder(), answer: answer}
	conn := createMockServer(t, statuses, node.broadcast, func(s *grpc.Server) { authtypes.RegisterQueryServer(s, node) })
	t.Cleanup(func() { _ = conn.Close() })
	signer, err := user.NewSigner(testfactory.TestKeyring(enc.Codec), enc.TxConfig, testfactory.ChainID, user.NewAccount(testfactory.TestAccName, 1, 0))
	require.NoError(t, err)
	txClient, err := user.NewTxClient(enc.Codec, signer, conn, enc.InterfaceRegistry, append(opts, user.WithPollTime(10*time.Millisecond))...)
	require.NoError(t, err)
	msg := bank.NewMsgSend(txClient.DefaultAddress(), testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))
	return node, txClient, []sdk.Msg{msg}
}

var fixedFee = []user.TxOption{user.SetGasLimit(100_000), user.SetFee(1_000)}

// A tx that left the mempool only because of a sequence gap stays tracked and not final. Its original bytes
// are sent again once the gap is filled. The client signs nothing at a sequence below it in the meantime.
func TestConfirmTxSequenceGapKeepsTx(t *testing.T) {
	gapStatus := &tx.TxStatusResponse{Status: core.TxStatusRejected, ExecutionCode: sdkerrors.ErrWrongSequence.ABCICode(), Error: sequenceLog(0, 1)}
	statuses := map[string][]*tx.TxStatusResponse{
		"TX0": {{Status: core.TxStatusRejected, ExecutionCode: sdkerrors.ErrTxTimeoutHeight.ABCICode(), Error: "tx timeout height"}},
		"TX1": {gapStatus, gapStatus, {Status: core.TxStatusCommitted, Height: 10}},
	}
	gap := true // guarded by node.mu
	node, txClient, msgs := setupScriptedNode(t, statuses, func(n int, seq uint64) *sdk.TxResponse {
		switch {
		case n < 2:
			return accepted(seq)
		case seq == 0:
			return timedOut()
		case gap:
			return mismatch(0, seq)
		}
		return accepted(seq)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	account := txClient.DefaultAccountName()
	sequence := func() uint64 { return txClient.Account(account).Sequence() }

	respA, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
	require.NoError(t, err)
	respB, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
	require.NoError(t, err)

	_, err = txClient.ConfirmTx(ctx, respA.TxHash)
	require.ErrorContains(t, err, "rejected by the node")
	require.NotErrorIs(t, err, user.ErrTxNotFinal)
	require.Equal(t, uint64(2), sequence(), "sequence must stay above the tracked tx")

	_, err = txClient.ConfirmTx(ctx, respB.TxHash)
	require.ErrorIs(t, err, user.ErrTxNotFinal)
	_, _, _, tracked := txClient.GetTxFromTxTracker(respB.TxHash)
	require.True(t, tracked)
	require.Equal(t, uint64(2), sequence())

	// Submitting the same messages again must not produce a tx below sequence 2.
	_, err = txClient.BroadcastTx(ctx, msgs, fixedFee...)
	require.ErrorIs(t, err, user.ErrSequenceMismatch)
	require.Equal(t, uint64(2), sequence())
	require.Equal(t, 1, node.distinctAt(0))
	require.Equal(t, 1, node.distinctAt(1))

	// Once the gap is filled the original bytes are sent again and commit.
	node.mu.Lock()
	gap = false
	node.mu.Unlock()
	resp, err := txClient.ConfirmTx(ctx, respB.TxHash)
	require.NoError(t, err)
	require.Equal(t, respB.TxHash, resp.TxHash)
	require.Equal(t, 1, node.distinctAt(1))
	_, _, _, tracked = txClient.GetTxFromTxTracker(respB.TxHash)
	require.False(t, tracked)
}

// A tx dropped at recheck for a reason that can change later is not reported
// as rejected. The next tx is signed at the same sequence, never above it.
func TestConfirmTxRejectedButStillValid(t *testing.T) {
	insufficientFunds := sdkerrors.ErrInsufficientFunds.ABCICode()
	statuses := map[string][]*tx.TxStatusResponse{
		"TX0": {{Status: core.TxStatusRejected, ExecutionCode: insufficientFunds, Error: "insufficient funds"}},
	}
	node, txClient, msgs := setupScriptedNode(t, statuses, func(n int, seq uint64) *sdk.TxResponse {
		switch n {
		case 1, 3:
			return &sdk.TxResponse{Code: insufficientFunds, Codespace: sdkerrors.RootCodespace, RawLog: "insufficient funds"}
		case 2:
			return mismatch(0, seq)
		}
		return accepted(seq)
	})
	ctx := context.Background()
	resp, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
	require.NoError(t, err)
	_, err = txClient.ConfirmTx(ctx, resp.TxHash)
	require.ErrorIs(t, err, user.ErrTxNotFinal)

	_, err = txClient.BroadcastTx(ctx, msgs, fixedFee...)
	require.NoError(t, err)
	// first tx, its resubmission, new tx, resubmission after the mismatch, new tx re-signed
	require.Equal(t, []uint64{0, 0, 1, 0, 0}, node.seqs)
	require.Equal(t, node.txs[0], node.txs[3])
}

// A sequence log that cannot be parsed does not widen the set of txs sent again. A tx stays tracked while
// the committed sequence is not above its sequence, whatever sequence the node expects. Once it is above,
// the tx is final and the local sequence is the committed one, queried once per pass.
func TestConfirmTxSequenceUsed(t *testing.T) {
	code := sdkerrors.ErrWrongSequence.ABCICode()
	statuses := map[string][]*tx.TxStatusResponse{"TX1": {{Status: core.TxStatusRejected, ExecutionCode: code, Error: "no sequence"}, {Status: core.TxStatusRejected, ExecutionCode: code, Error: sequenceLog(0, 1)}}}
	node, txClient, msgs := setupScriptedNode(t, statuses, func(n int, seq uint64) *sdk.TxResponse {
		if n < 2 {
			return accepted(seq)
		}
		return mismatch(5, seq)
	})
	_, err := txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
	require.NoError(t, err)
	resp, err := txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
	require.NoError(t, err)
	_, err = txClient.ConfirmTx(context.Background(), resp.TxHash)
	require.ErrorIs(t, err, user.ErrTxNotFinal)
	require.Equal(t, []uint64{0, 1, 1}, node.seqs)
	require.Equal(t, uint64(2), txClient.Account(txClient.DefaultAccountName()).Sequence())
	node.committed.Store(4)
	_, err = txClient.ConfirmTx(context.Background(), resp.TxHash)
	require.ErrorContains(t, err, "rejected by the node")
	require.Equal(t, []uint64{0, 1, 1, 0, 1}, node.seqs)
	require.Equal(t, int32(2), node.queries.Load())
	require.Equal(t, uint64(4), txClient.Account(txClient.DefaultAccountName()).Sequence())
}

// The client signs again at the sequence of its highest pruned tx when the node expects that sequence: the two
// txs share the sequence, so at most one of them executes.
func TestPrunedTxAtExpectedSequenceIsReplaced(t *testing.T) {
	ctx := context.Background()
	t.Run("broadcasting after a sequence mismatch", func(t *testing.T) {
		node, txClient, msgs := setupScriptedNode(t, nil, func(n int, seq uint64) *sdk.TxResponse {
			// The tx at sequence 0 left every mempool, so the node expects 0 again.
			if n >= 1 && seq != 0 {
				return mismatch(0, seq)
			}
			return accepted(seq)
		})
		_, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		txClient.AgeTxTrackerForTest(time.Hour)

		_, err = txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		require.Equal(t, 2, node.distinctAt(0))
		require.Equal(t, uint64(1), txClient.Account(txClient.DefaultAccountName()).Sequence())
	})

	t.Run("confirming a rejected tx at it", func(t *testing.T) {
		statuses := map[string][]*tx.TxStatusResponse{"TX0": {{Status: core.TxStatusRejected, ExecutionCode: sdkerrors.ErrTxTimeoutHeight.ABCICode(), Error: "tx timeout height"}}}
		_, txClient, msgs := setupScriptedNode(t, statuses, func(n int, seq uint64) *sdk.TxResponse {
			switch n {
			case 1:
				return mismatch(0, seq)
			case 3:
				return timedOut()
			}
			return accepted(seq)
		})
		_, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		txClient.AgeTxTrackerForTest(time.Hour)
		resp, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		require.Equal(t, uint64(1), txClient.Account(txClient.DefaultAccountName()).Sequence())

		_, err = txClient.ConfirmTx(ctx, resp.TxHash)
		require.ErrorContains(t, err, "rejected by the node")
		require.Equal(t, uint64(0), txClient.Account(txClient.DefaultAccountName()).Sequence())
	})
}

// A tx pruned from the tracker can still execute, so the client never signs below the sequence of its highest
// pruned tx, where a new tx would let a pruned tx above it execute as well.
func TestPrunedTxKeepsSequence(t *testing.T) {
	ctx := context.Background()
	t.Run("broadcasting after a sequence mismatch", func(t *testing.T) {
		node, txClient, msgs := setupScriptedNode(t, nil, func(n int, seq uint64) *sdk.TxResponse {
			if n < 2 {
				return accepted(seq)
			}
			// The node lost the tx at sequence 0, so the one at 1 waits above a gap.
			return mismatch(0, seq)
		})
		for range 2 {
			_, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
			require.NoError(t, err)
		}
		txClient.AgeTxTrackerForTest(time.Hour)

		_, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.ErrorIs(t, err, user.ErrSequenceMismatch)
		require.Equal(t, 1, node.distinctAt(0))
		require.Equal(t, 1, node.distinctAt(1))
		require.Equal(t, uint64(2), txClient.Account(txClient.DefaultAccountName()).Sequence())
	})

	t.Run("confirming a rejected tx below it", func(t *testing.T) {
		statuses := map[string][]*tx.TxStatusResponse{"TX0": {{Status: core.TxStatusRejected, ExecutionCode: sdkerrors.ErrTxTimeoutHeight.ABCICode(), Error: "tx timeout height"}}}
		_, txClient, msgs := setupScriptedNode(t, statuses, func(n int, seq uint64) *sdk.TxResponse {
			switch {
			case n < 2:
				return accepted(seq)
			case seq == 0:
				return timedOut()
			}
			return &sdk.TxResponse{Code: sdkerrors.ErrInsufficientFee.ABCICode(), Codespace: sdkerrors.RootCodespace, RawLog: "insufficient fee"}
		})
		respA, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		respB, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		txClient.AgeTxTrackerForTest(time.Hour, respB.TxHash)
		// This broadcast fails, but prunes the tx at sequence 1.
		_, err = txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.Error(t, err)

		_, err = txClient.ConfirmTx(ctx, respA.TxHash)
		require.ErrorContains(t, err, "rejected by the node")
		require.Equal(t, uint64(2), txClient.Account(txClient.DefaultAccountName()).Sequence())
	})
}

func TestBroadcastSequenceMismatchRetriesAreBounded(t *testing.T) {
	t.Run("node always reports a mismatch", func(t *testing.T) {
		node, txClient, msgs := setupScriptedNode(t, nil, func(_ int, seq uint64) *sdk.TxResponse {
			return mismatch(seq+1, seq)
		})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.ErrorIs(t, err, user.ErrSequenceMismatch)
		var broadcastErr *user.BroadcastTxError
		require.ErrorAs(t, err, &broadcastErr)
		require.LessOrEqual(t, len(node.txs), 2)
	})

	// The node lost the first tx, or reports a mismatch while it still holds it.
	for name, held := range map[string]bool{"tracked tx is sent again instead of signing at its sequence": false, "tracked tx is still in the mempool": true} {
		t.Run(name, func(t *testing.T) {
			node, txClient, msgs := setupScriptedNode(t, nil, func(n int, seq uint64) *sdk.TxResponse {
				switch {
				case n == 1:
					return mismatch(0, seq)
				case n == 2 && held:
					return nil
				}
				return accepted(seq)
			})
			_, err := txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
			require.NoError(t, err)
			_, err = txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
			require.NoError(t, err)
			require.Equal(t, []uint64{0, 1, 0, 1}, node.seqs)
			require.Equal(t, node.txs[0], node.txs[2])
			require.Equal(t, node.txs[1], node.txs[3])
			require.Equal(t, uint64(2), txClient.Account(txClient.DefaultAccountName()).Sequence())
		})
	}

	t.Run("sequence of a tracked tx is reused once the tx is past its timeout height", func(t *testing.T) {
		node, txClient, msgs := setupScriptedNode(t, nil, func(n int, seq uint64) *sdk.TxResponse {
			switch n {
			case 1:
				return mismatch(0, seq)
			case 2:
				return timedOut()
			}
			return accepted(seq)
		})
		_, err := txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
		require.NoError(t, err)
		_, err = txClient.BroadcastTx(context.Background(), msgs, fixedFee...)
		require.NoError(t, err)
		require.Equal(t, []uint64{0, 1, 0, 0}, node.seqs)
		require.Equal(t, node.txs[0], node.txs[2])
		require.Equal(t, uint64(1), txClient.Account(txClient.DefaultAccountName()).Sequence())
	})
}

func TestEstimateGasSequenceMismatchRetriesAreBounded(t *testing.T) {
	estimator := setupEstimatorServiceWithErr(t, status.Error(codes.Unknown, sequenceLog(3, 0)))
	txClient, conns := setupTxClientWithMockServers(t, []BroadcastHandler{nil}, nil, user.WithEstimatorService(estimator.conn))
	defer conns[0].Close()
	msg := bank.NewMsgSend(txClient.DefaultAddress(), txClient.DefaultAddress(), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := txClient.EstimateGasPriceAndUsage(ctx, []sdk.Msg{msg}, 1)
	require.ErrorIs(t, err, user.ErrSequenceMismatch)
	require.LessOrEqual(t, estimator.calls.Load(), int32(2))
	_, err = txClient.BroadcastTx(ctx, []sdk.Msg{msg})
	require.ErrorIs(t, err, user.ErrSequenceMismatch)
}

// EstimateGasPriceAndUsage is safe to call while other calls sign and confirm.
func TestEstimateGasConcurrentWithBroadcast(t *testing.T) {
	estimator := setupEstimatorServiceWithErr(t, status.Error(codes.Unknown, sequenceLog(0, 1)))
	statuses := map[string][]*tx.TxStatusResponse{"TX0": {{Status: core.TxStatusCommitted, Height: 10}}}
	_, txClient, msgs := setupScriptedNode(t, statuses, func(int, uint64) *sdk.TxResponse { return accepted(0) }, user.WithEstimatorService(estimator.conn))
	ctx, done := context.Background(), make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			if _, _, err := txClient.EstimateGasPriceAndUsage(ctx, msgs, 1); !errors.Is(err, user.ErrSequenceMismatch) {
				t.Errorf("unexpected error: %v", err)
			}
		}
	}()
	for range 20 {
		resp, err := txClient.BroadcastTx(ctx, msgs, fixedFee...)
		require.NoError(t, err)
		_, err = txClient.ConfirmTx(ctx, resp.TxHash)
		require.NoError(t, err)
	}
	<-done
}

// On a real node, tx A misses its timeout height, so tx B behind it leaves the mempool because of the
// sequence gap. B must execute exactly once, also when the caller submits its messages again.
func TestSequenceGapTxExecutesOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping testnode test in short mode")
	}
	const sendAmount = 1_000_000

	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	cfg := testnode.DefaultConfig().WithFundedAccounts(accounts...).WithDelayedPrecommitTimeout(3 * time.Second)
	cctx, _, _ := testnode.NewNetwork(t, cfg)
	_, err := cctx.WaitForHeight(2)
	require.NoError(t, err)
	setup := func() *user.TxClient {
		c, err := user.SetupTxClient(cctx.GoContext(), cctx.Keyring, cctx.GRPCClient, enc,
			user.WithPollTime(100*time.Millisecond), user.WithDefaultAccount(accounts[0]))
		require.NoError(t, err)
		return c
	}
	txClient := setup()
	sender := txClient.DefaultAddress()
	recipient := testnode.RandomAddress().(sdk.AccAddress)
	received := func() int64 {
		resp, err := bank.NewQueryClient(cctx.GRPCClient).Balance(cctx.GoContext(), &bank.QueryBalanceRequest{Address: recipient.String(), Denom: appconsts.BondDenom})
		require.NoError(t, err)
		return resp.Balance.Amount.Int64()
	}
	filler := []sdk.Msg{bank.NewMsgSend(sender, testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))}
	payment := []sdk.Msg{bank.NewMsgSend(sender, recipient, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, sendAmount)))}

	// Broadcast A and B while the node already votes on the next block, so that A misses its timeout height.
	require.NoError(t, cctx.WaitForNextBlock())
	height, err := cctx.LatestHeight()
	require.NoError(t, err)
	time.Sleep(1500 * time.Millisecond)
	ctx, cancel := context.WithTimeout(cctx.GoContext(), 90*time.Second)
	defer cancel()
	respA, err := txClient.BroadcastTx(ctx, filler, append(fixedFee, user.SetTimeoutHeight(uint64(height+1)))...)
	require.NoError(t, err)
	respB, err := txClient.BroadcastTx(ctx, payment, fixedFee...)
	require.NoError(t, err)

	_, err = txClient.ConfirmTx(ctx, respA.TxHash)
	require.ErrorContains(t, err, "rejected by the node")
	_, err = txClient.ConfirmTx(ctx, respB.TxHash)
	require.ErrorIs(t, err, user.ErrTxNotFinal)

	// The caller submits the payment again: the client does not sign it below B.
	_, err = txClient.SubmitTx(ctx, payment, fixedFee...)
	require.ErrorIs(t, err, user.ErrSequenceMismatch)
	require.Zero(t, received())

	// Another client of the account fills the gap. The first client then sends B again and B commits.
	_, err = setup().SubmitTx(ctx, filler, fixedFee...)
	require.NoError(t, err)
	resp, err := txClient.ConfirmTx(ctx, respB.TxHash)
	require.NoError(t, err)
	require.Equal(t, respB.TxHash, resp.TxHash)
	// The node reports B as committed before the app commits the state of that block, so wait for the balance.
	require.Eventually(t, func() bool { return received() == sendAmount }, 10*time.Second, 100*time.Millisecond)

	// The first client continues. The node answers a tx still in its mempool with the error the client expects.
	require.NoError(t, cctx.WaitForNextBlock())
	respC, err := txClient.BroadcastTx(ctx, filler, fixedFee...)
	require.NoError(t, err)
	_, _, txBytes, _ := txClient.GetTxFromTxTracker(respC.TxHash)
	_, err = sdktx.NewServiceClient(cctx.GRPCClient).BroadcastTx(ctx, &sdktx.BroadcastTxRequest{TxBytes: txBytes, Mode: sdktx.BroadcastMode_BROADCAST_MODE_SYNC})
	require.ErrorContains(t, err, cat.ErrTxInMempool.Error())
	_, err = txClient.ConfirmTx(ctx, respC.TxHash)
	require.NoError(t, err)
	require.EqualValues(t, sendAmount, received())
}
