package user

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	sdkmath "cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	apperrors "github.com/celestiaorg/celestia-app/v13/app/errors"
	"github.com/celestiaorg/celestia-app/v13/app/grpc/gasestimation"
	"github.com/celestiaorg/celestia-app/v13/app/grpc/tx"
	"github.com/celestiaorg/celestia-app/v13/app/params"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	minfeetypes "github.com/celestiaorg/celestia-app/v13/x/minfee/types"
	"github.com/celestiaorg/go-square/v4/share"
	blobtx "github.com/celestiaorg/go-square/v4/tx"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cometbft/cometbft/mempool/cat"
	"github.com/cometbft/cometbft/rpc/core"
	"github.com/cosmos/cosmos-sdk/client"
	tmservice "github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	nodeservice "github.com/cosmos/cosmos-sdk/client/grpc/node"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdktypes "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	sdktx "github.com/cosmos/cosmos-sdk/types/tx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	DefaultPollTime          = 1 * time.Second
	txTrackerPruningInterval = 10 * time.Minute
	// Gas limits for initialization transactions
	SendGasLimit         = 100000
	FeegrantGasLimit     = 800000
	DefaultWorkerBalance = 1
	// defaultEvictionPollTimeout is the timeout for checking if an evicted transaction
	// gets committed after experiencing a broadcast error during resubmission
	defaultEvictionPollTimeout = 3 * time.Minute
	// maxSequenceRetries is how often one call retries after a sequence mismatch.
	maxSequenceRetries = 1
)

var (
	errTxQueueNotStarted    = errors.New("tx queue not started")
	errTxQueueNotConfigured = errors.New("tx queue not configured")

	// ErrTxNotFinal is returned by ConfirmTx for a transaction that is in no block
	// and no mempool, but can still execute later. Do not sign its messages again.
	ErrTxNotFinal = errors.New("transaction is not final and may still execute")
	// ErrSequenceMismatch matches an error caused by a sequence the client did not move to.
	ErrSequenceMismatch = errors.New("account sequence mismatch")
)

type Option func(client *TxClient)

// txInfo is a struct that holds the sequence and the signer of a transaction
// in the local tx pool.
type txInfo struct {
	sequence  uint64
	signer    string
	timestamp time.Time
	txBytes   []byte
	// dead is set once the node has shown that txBytes can no longer be committed.
	dead bool
}

// TxResponse is a response from the chain after
// a transaction has been submitted.
type TxResponse struct {
	// Height is the block height at which the transaction was included on-chain.
	Height    int64
	TxHash    string
	Code      uint32
	Codespace string
	GasWanted int64
	GasUsed   int64
	Signers   []string
}

// BroadcastTxError is an error that occurs when broadcasting a transaction.
type BroadcastTxError struct {
	TxHash string
	Code   uint32
	// ErrorLog is the error output of the app's logger
	ErrorLog  string
	Codespace string
}

func (e *BroadcastTxError) Error() string {
	return fmt.Sprintf("broadcast tx error: hash %s error: %s code: %d", e.TxHash, e.ErrorLog, e.Code)
}

// Is reports a sequence mismatch as ErrSequenceMismatch.
func (e *BroadcastTxError) Is(target error) bool {
	return target == ErrSequenceMismatch && apperrors.IsNonceMismatchCode(e.Code)
}

// asSequenceMismatch makes a gas estimation sequence mismatch match ErrSequenceMismatch.
func asSequenceMismatch(err error) error {
	if strings.Contains(err.Error(), sdkerrors.ErrWrongSequence.Error()) {
		return fmt.Errorf("%w: %w", ErrSequenceMismatch, err)
	}
	return err
}

// ExecutionError is an error that occurs when a transaction gets executed.
type ExecutionError struct {
	TxHash string
	Code   uint32
	// ErrorLog is the error output of the app's logger
	ErrorLog  string
	Codespace string
	GasWanted int64
	GasUsed   int64
}

func (e *ExecutionError) Error() string {
	return fmt.Sprintf("tx execution failed with code %d: %s", e.Code, e.ErrorLog)
}

// buildTxResponse populates the TxResponse from the TxStatus response
func (client *TxClient) buildTxResponse(txHash string, statusResp *tx.TxStatusResponse) *TxResponse {
	return &TxResponse{
		Height:    statusResp.Height,
		TxHash:    txHash,
		Code:      statusResp.ExecutionCode,
		Codespace: statusResp.Codespace,
		GasWanted: statusResp.GasWanted,
		GasUsed:   statusResp.GasUsed,
		Signers:   statusResp.Signers,
	}
}

// buildExecutionError populates the ExecutionError from the TxStatus response
func (client *TxClient) buildExecutionError(txHash string, statusResp *tx.TxStatusResponse) *ExecutionError {
	return &ExecutionError{
		TxHash:    txHash,
		ErrorLog:  statusResp.Error,
		Codespace: statusResp.Codespace,
		Code:      statusResp.ExecutionCode,
		GasWanted: statusResp.GasWanted,
		GasUsed:   statusResp.GasUsed,
	}
}

// WithPollTime sets a custom polling interval with which to check if a transaction has been submitted
func WithPollTime(time time.Duration) Option {
	return func(c *TxClient) {
		c.pollTime = time
	}
}

func WithDefaultAddress(address sdktypes.AccAddress) Option {
	return func(c *TxClient) {
		record, err := c.signer.keys.KeyByAddress(address)
		if err != nil {
			panic(err)
		}
		c.defaultAccount = record.Name
		c.defaultAddress = address
	}
}

func WithDefaultAccount(name string) Option {
	return func(c *TxClient) {
		rec, err := c.signer.keys.Key(name)
		if err != nil {
			panic(err)
		}
		addr, err := rec.GetAddress()
		if err != nil {
			panic(err)
		}
		c.defaultAccount = name
		c.defaultAddress = addr

		// Update worker 0's account if tx queue already exists
		if c.txQueue != nil && len(c.txQueue.workers) > 0 {
			c.txQueue.workers[0].accountName = name
			c.txQueue.workers[0].address = addr.String()
		}
	}
}

// WithEstimatorService allows a user to provide a connection to a special gas
// estimation service to be used by the TxClient for estimating gas price
// and usage.
func WithEstimatorService(conn *grpc.ClientConn) Option {
	return func(c *TxClient) {
		c.gasEstimationClient = gasestimation.NewGasEstimatorClient(conn)
	}
}

// WithAdditionalCoreEndpoints adds additional core endpoints to the TxClient.
// For transaction submission, the client will attempt to use the primary endpoint
// and the first two additional endpoints provided via this option.
func WithAdditionalCoreEndpoints(conns []*grpc.ClientConn) Option {
	return func(c *TxClient) {
		c.conns = append(c.conns, conns...)
	}
}

// WithTxWorkers enables parallel transaction submission with the specified number of worker accounts.
// Worker accounts are automatically generated with hardcoded names unless numWorkers is 1, in which case
// the existing default account is used. Workers are initialized automatically when SetupTxClient is
// called.
func WithTxWorkers(numWorkers int) Option {
	if numWorkers <= 0 {
		return func(*TxClient) {}
	}

	return func(c *TxClient) {
		c.txQueue = newTxQueue(c, numWorkers)
	}
}

// WithParallelQueueSize sets the buffer size for the parallel submission job queue.
// Default is 100 if not specified.
func WithParallelQueueSize(size int) Option {
	return func(c *TxClient) {
		c.parallelQueueSize = size
	}
}

// TxClient is an abstraction for building, signing, and broadcasting Celestia transactions
// It supports multiple accounts.
// TxClient is thread-safe.
type TxClient struct {
	mtx      sync.Mutex
	cdc      codec.Codec
	signer   *Signer
	registry codectypes.InterfaceRegistry
	// list of core endpoints for tx submission (primary + additional)
	conns []*grpc.ClientConn
	// how often to poll the network for confirmation of a transaction
	pollTime time.Duration
	// how long to keep polling an evicted tx after a failed resubmission
	evictionPollTimeout time.Duration
	// sets the default account with which to submit transactions
	defaultAccount string
	defaultAddress sdktypes.AccAddress
	// txTracker maps the tx hash to the Sequence and signer of the transaction
	// that was submitted to the chain
	txTracker map[string]txInfo
	// minSequence maps a signer to one above the sequence of its highest pruned tx, which can still execute.
	// The signer may sign again at that tx's sequence, but not below it: see canSignAt.
	minSequence         map[string]uint64
	gasEstimationClient gasestimation.GasEstimatorClient
	// txQueue manages parallel transaction submission when enabled
	txQueue *txQueue
	// parallelQueueSize is the buffer size used when starting the tx queue.
	parallelQueueSize int

	// confirmationMu guards statusFeed, shared by ConfirmTxSubscription callers.
	confirmationMu sync.Mutex
	statusFeed     *statusFeed
}

// NewTxClient returns a new TxClient
func NewTxClient(
	cdc codec.Codec,
	signer *Signer,
	conn *grpc.ClientConn,
	registry codectypes.InterfaceRegistry,
	options ...Option,
) (*TxClient, error) {
	records, err := signer.keys.List()
	if err != nil {
		return nil, fmt.Errorf("retrieving keys: %w", err)
	}

	if len(records) == 0 {
		return nil, errors.New("signer must have at least one key")
	}

	addr, err := records[0].GetAddress()
	if err != nil {
		return nil, err
	}

	txClient := &TxClient{
		signer:              signer,
		registry:            registry,
		conns:               []*grpc.ClientConn{conn},
		pollTime:            DefaultPollTime,
		evictionPollTimeout: defaultEvictionPollTimeout,
		defaultAccount:      records[0].Name,
		defaultAddress:      addr,
		txTracker:           make(map[string]txInfo),
		minSequence:         make(map[string]uint64),
		cdc:                 cdc,
		gasEstimationClient: gasestimation.NewGasEstimatorClient(conn),
		parallelQueueSize:   defaultParallelQueueSize,
	}

	for _, opt := range options {
		opt(txClient)
	}

	// Always create a tx queue with at least 1 worker (the default account)
	// unless already configured by WithTxWorkers option
	if txClient.txQueue == nil {
		txClient.txQueue = newTxQueue(txClient, 1)
	}

	return txClient, nil
}

// SetupTxClient initializes a TxClient by querying the chain ID and account
// details for all accounts in the keyring, then starts the transaction queue.
// The queue runs until the provided context is cancelled.
func SetupTxClient(
	ctx context.Context,
	keys keyring.Keyring,
	conn *grpc.ClientConn,
	encCfg encoding.Config,
	options ...Option,
) (*TxClient, error) {
	// consider wrapping ctx with timeout for short-lived setup operations

	resp, err := tmservice.NewServiceClient(conn).GetNodeInfo(
		ctx,
		&tmservice.GetNodeInfoRequest{},
	)
	if err != nil {
		return nil, err
	}

	chainID := resp.DefaultNodeInfo.Network

	records, err := keys.List()
	if err != nil {
		return nil, err
	}

	accounts := make([]*Account, 0, len(records))
	for _, record := range records {
		addr, err := record.GetAddress()
		if err != nil {
			return nil, err
		}
		accNum, seqNum, err := QueryAccount(ctx, conn, encCfg.InterfaceRegistry, addr)
		if err != nil {
			// skip over the accounts that don't exist in state
			continue
		}

		accounts = append(accounts, NewAccount(record.Name, accNum, seqNum))
	}

	signer, err := NewSigner(keys, encCfg.TxConfig, chainID, accounts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create signer: %w", err)
	}

	txClient, err := NewTxClient(encCfg.Codec, signer, conn, encCfg.InterfaceRegistry, options...)
	if err != nil {
		return nil, err
	}

	if err := txClient.txQueue.start(ctx); err != nil {
		return nil, fmt.Errorf("failed to start tx queue: %w", err)
	}

	return txClient, nil
}

// SubmitPayForBlob forms a transaction from the provided blobs, signs it, and submits it to the chain.
// TxOptions may be provided to set the fee and gas limit.
// This method broadcasts the transaction and waits for confirmation using the default account.
func (client *TxClient) SubmitPayForBlob(ctx context.Context, blobs []*share.Blob, opts ...TxOption) (*TxResponse, error) {
	return client.SubmitPayForBlobWithAccount(ctx, client.defaultAccount, blobs, opts...)
}

// SubmitPayForBlobToQueue submits blobs to the parallel transaction queue and blocks until confirmed.
// TxOptions may be provided to set the fee and gas limit. This method uses the tx queue infrastructure
// for parallel submission.
func (client *TxClient) SubmitPayForBlobToQueue(ctx context.Context, blobs []*share.Blob, opts ...TxOption) (*TxResponse, error) {
	resultsC := make(chan SubmissionResult, 1)
	defer close(resultsC)

	client.QueueBlob(ctx, resultsC, blobs, opts...)

	// Block waiting for the result
	result := <-resultsC
	if result.Error != nil {
		return result.TxResponse, result.Error
	}

	return result.TxResponse, nil
}

// QueueBlob submits blobs to the parallel transaction queue without blocking. The result will be sent
// to the provided channel when the transaction is confirmed. The caller is responsible for creating and
// closing the result channel.
func (client *TxClient) QueueBlob(ctx context.Context, resultC chan SubmissionResult, blobs []*share.Blob, opts ...TxOption) {
	if client.txQueue == nil {
		resultC <- SubmissionResult{Error: errTxQueueNotConfigured}
		return
	}

	if !client.txQueue.isStarted() {
		resultC <- SubmissionResult{Error: errTxQueueNotStarted}
		return
	}

	job := &SubmissionJob{
		Blobs:    blobs,
		Options:  opts,
		Ctx:      ctx,
		ResultsC: resultC,
	}

	client.txQueue.submitJob(job)
}

// SubmitPayForBlobWithAccount forms a transaction from the provided blobs, signs it with the provided account, and submits it to the chain.
// TxOptions may be provided to set the fee and gas limit.
func (client *TxClient) SubmitPayForBlobWithAccount(ctx context.Context, accountName string, blobs []*share.Blob, opts ...TxOption) (*TxResponse, error) {
	resp, err := client.BroadcastPayForBlobWithAccount(ctx, accountName, blobs, opts...)
	if err != nil {
		return nil, err
	}

	span := trace.SpanFromContext(ctx)
	span.AddEvent("txclient: broadcasted PFB with account", trace.WithAttributes(
		attribute.Int("num_blobs", len(blobs)),
		attribute.String("account", accountName),
	))

	return client.ConfirmTx(ctx, resp.TxHash)
}

// BroadcastPayForBlob signs and broadcasts a transaction to pay for blobs.
// It does not confirm that the transaction has been committed on chain.
// If no gas or gas price is set, it will estimate the gas and use
// the max effective gas price: max(localMinGasPrice, networkMinGasPrice).
func (client *TxClient) BroadcastPayForBlob(ctx context.Context, blobs []*share.Blob, opts ...TxOption) (*sdktypes.TxResponse, error) {
	return client.BroadcastPayForBlobWithAccount(ctx, client.defaultAccount, blobs, opts...)
}

func (client *TxClient) BroadcastPayForBlobWithAccount(ctx context.Context, accountName string, blobs []*share.Blob, opts ...TxOption) (*sdktypes.TxResponse, error) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	if err := client.checkAccountLoaded(ctx, accountName); err != nil {
		return nil, err
	}
	acc, exists := client.signer.accounts[accountName]
	if !exists {
		return nil, fmt.Errorf("account %s not found", accountName)
	}
	signer := acc.Address().String()
	msg, err := blobtypes.NewMsgPayForBlobs(signer, 0, blobs...)
	if err != nil {
		return nil, err
	}
	gasPrice, gasLimit, err := client.estimateGasPriceAndUsage(ctx, []sdktypes.Msg{msg}, gasestimation.TxPriority_TX_PRIORITY_MEDIUM, opts...)
	if err != nil {
		return nil, err
	}
	fee := uint64(math.Ceil(gasPrice * float64(gasLimit)))
	// prepend calculated params, so it can be overwritten in case the user has specified it.
	opts = append([]TxOption{SetGasLimit(gasLimit), SetFee(fee)}, opts...)

	txBytes, _, err := client.signer.CreatePayForBlobs(accountName, blobs, opts...)
	if err != nil {
		return nil, err
	}

	return client.routeTx(ctx, txBytes, accountName)
}

// SubmitTx forms a transaction from the provided messages, signs it, and submits it to the chain. TxOptions
// may be provided to set the fee and gas limit.
//
// An error does not mean the transaction can no longer execute: see ConfirmTx.
func (client *TxClient) SubmitTx(ctx context.Context, msgs []sdktypes.Msg, opts ...TxOption) (*TxResponse, error) {
	resp, err := client.BroadcastTx(ctx, msgs, opts...)
	if err != nil {
		return nil, err
	}

	return client.ConfirmTx(ctx, resp.TxHash)
}

// BroadcastTx signs a transaction with the provided messages and sends it to the node. It does not wait for
// the transaction to be committed. A signed transaction stays valid until its account sequence is used or its
// timeout height passes, so an error does not mean it can no longer execute. An error matching
// ErrSequenceMismatch means the client did not sign at the sequence the node expects: earlier transactions
// can still execute above it.
func (client *TxClient) BroadcastTx(ctx context.Context, msgs []sdktypes.Msg, opts ...TxOption) (*sdktypes.TxResponse, error) {
	client.mtx.Lock()
	defer client.mtx.Unlock()

	// prune transactions that are older than 10 minutes
	// pruning has to be done in broadcast, since users
	// might not always call ConfirmTx().
	client.pruneTxTracker()

	account, err := client.getAccountNameFromMsgs(msgs)
	if err != nil {
		return nil, err
	}

	if err := client.checkAccountLoaded(ctx, account); err != nil {
		return nil, err
	}

	txBuilder, err := client.signer.txBuilder(msgs, opts...)
	if err != nil {
		return nil, err
	}

	hasUserSetFee := false
	for _, coin := range txBuilder.GetTx().GetFee() {
		if coin.Denom == appconsts.BondDenom {
			hasUserSetFee = true
			break
		}
	}

	gasLimit := txBuilder.GetTx().GetGas()
	if gasLimit == 0 {
		if !hasUserSetFee {
			// add at least 1utia as fee to builder as it affects gas calculation.
			txBuilder.SetFeeAmount(sdktypes.NewCoins(sdktypes.NewCoin(appconsts.BondDenom, sdkmath.NewInt(1))))
		}
		gasLimit, err = client.estimateGas(ctx, txBuilder)
		if err != nil {
			// If not a sequence mismatch, return the error.
			if ok, err := client.handleSequenceMismatch(ctx, err, txBuilder); !ok {
				return nil, err
			}

			// Retry gas estimation with the corrected sequence.
			gasLimit, err = client.estimateGas(ctx, txBuilder)
			if err != nil {
				return nil, fmt.Errorf("retrying gas estimation: %w", asSequenceMismatch(err))
			}
		}
		txBuilder.SetGasLimit(gasLimit)
	}

	if !hasUserSetFee {
		fee := int64(math.Ceil(appconsts.DefaultMinGasPrice * float64(gasLimit)))
		txBuilder.SetFeeAmount(sdktypes.NewCoins(sdktypes.NewCoin(appconsts.BondDenom, sdkmath.NewInt(fee))))
	}

	account, _, err = client.signer.signTransaction(txBuilder)
	if err != nil {
		return nil, err
	}

	txBytes, err := client.signer.EncodeTx(txBuilder.GetTx())
	if err != nil {
		return nil, err
	}

	return client.routeTx(ctx, txBytes, account)
}

// handleSequenceMismatch reports whether the caller can sign and try again, see reconcileSequence.
func (client *TxClient) handleSequenceMismatch(ctx context.Context, sequenceErr error, txBuilder client.TxBuilder) (bool, error) {
	account, err := client.signer.findAccount(txBuilder)
	if err != nil {
		return false, err
	}
	if !strings.Contains(sequenceErr.Error(), sdkerrors.ErrWrongSequence.Error()) {
		return false, sequenceErr
	}

	parsedErr := extractSequenceError(sequenceErr.Error())

	expectedSequence, err := apperrors.ParseExpectedSequence(parsedErr)
	if err != nil {
		return false, fmt.Errorf("parsing sequence mismatch: %w. RawLog: %s", err, err)
	}

	_, ok, err := client.reconcileSequence(ctx, account.Name(), expectedSequence)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("%w: %w", ErrSequenceMismatch, sequenceErr)
	}
	return true, nil
}

// reconcileSequence acts on the sequence the node expects for signer. It first sends the tracked transactions
// at or above expected again. If the node holds them, the caller can retry at the unchanged sequence. moved
// reports that the local sequence is now expected, which happens only when no tracked transaction above
// expected can still execute. ok is false when neither is possible. The caller must hold the mutex.
func (client *TxClient) reconcileSequence(ctx context.Context, signer string, expected uint64) (moved, ok bool, err error) {
	alive, blocked, _, err := client.resubmitTracked(ctx, signer, expected, math.MaxUint64)
	if err != nil || (len(blocked) > 0 && blocked[len(blocked)-1] > expected) || !client.canSignAt(signer, expected) {
		return false, false, err
	}
	if alive > 0 {
		return false, true, nil
	}
	if err := client.signer.SetSequence(signer, expected); err != nil {
		return false, false, fmt.Errorf("setting sequence: %w", err)
	}
	return true, true, nil
}

// resubmitTracked sends the original bytes of the tracked transactions of signer with a sequence in [from,
// to] again, lowest sequence first. It marks as dead the ones past their timeout height or below the
// committed sequence, counts the ones the node holds as alive, and returns the sequences of the others as
// blocked: they can still execute later. committed is zero unless a sequence mismatch made the query
// necessary. The caller must hold the mutex.
func (client *TxClient) resubmitTracked(ctx context.Context, signer string, from, to uint64) (alive int, blocked []uint64, committed uint64, err error) {
	var hashes []string
	for hash, info := range client.txTracker {
		if info.signer == signer && !info.dead && info.sequence >= from && info.sequence <= to {
			hashes = append(hashes, hash)
		}
	}
	slices.SortFunc(hashes, func(a, b string) int {
		return cmp.Compare(client.txTracker[a].sequence, client.txTracker[b].sequence)
	})
	queried := false
	for _, hash := range hashes {
		info := client.txTracker[hash]
		_, err := client.sendTxToConnection(ctx, client.conns[0], info.txBytes)
		// A node that still holds the tx in its mempool answers with a plain error.
		if err == nil || strings.Contains(err.Error(), cat.ErrTxInMempool.Error()) {
			alive++
			continue
		}
		var broadcastErr *BroadcastTxError
		if !errors.As(err, &broadcastErr) {
			return 0, nil, 0, err
		}
		// The node's expected sequence counts pending txs; only the committed one shows a sequence was used.
		if expected, err := apperrors.ParseExpectedSequence(broadcastErr.ErrorLog); !queried && err == nil && expected > info.sequence && apperrors.IsNonceMismatchCode(broadcastErr.Code) {
			if _, committed, err = QueryAccount(ctx, client.conns[0], client.registry, client.signer.Account(signer).Address()); err != nil {
				return 0, nil, 0, fmt.Errorf("querying committed sequence: %w", err)
			}
			queried = true
		}
		inRoot := broadcastErr.Codespace == sdkerrors.RootCodespace
		switch {
		case inRoot && broadcastErr.Code == sdkerrors.ErrTxInMempoolCache.ABCICode():
			alive++
		case inRoot && broadcastErr.Code == sdkerrors.ErrTxTimeoutHeight.ABCICode(), committed > info.sequence:
			info.dead = true
			client.txTracker[hash] = info
		default:
			blocked = append(blocked, info.sequence)
		}
	}
	return alive, blocked, committed, nil
}

// routeTx routes to single or multi-connection handling
func (client *TxClient) routeTx(ctx context.Context, txBytes []byte, signer string) (*sdktypes.TxResponse, error) {
	span := trace.SpanFromContext(ctx)

	if len(client.conns) > 1 {
		span.AddEvent("txclient: broadcasting PFB to multiple endpoints",
			trace.WithAttributes(attribute.Int("num_endpoints", len(client.conns))),
		)
		return client.submitToMultipleConnections(ctx, txBytes, signer)
	}
	span.AddEvent("txclient: broadcasting PFB to single endpoint")
	return client.submitToSingleConnection(ctx, txBytes, signer)
}

// submitToSingleConnection submits to a single connection. After a sequence mismatch it retries at most
// maxSequenceRetries times, and signs at the node's expected sequence only if reconcileSequence allows it.
func (client *TxClient) submitToSingleConnection(ctx context.Context, txBytes []byte, signer string) (*sdktypes.TxResponse, error) {
	span := trace.SpanFromContext(ctx)

	resp, err := client.sendTxToConnection(ctx, client.conns[0], txBytes)
	for retry := 0; err != nil && retry < maxSequenceRetries; retry++ {
		broadcastTxErr, ok := err.(*BroadcastTxError)
		if !ok || !apperrors.IsNonceMismatchCode(broadcastTxErr.Code) {
			break
		}
		expectedSequence, parseErr := apperrors.ParseExpectedSequence(broadcastTxErr.ErrorLog)
		if parseErr != nil {
			break
		}
		moved, ok, reconcileErr := client.reconcileSequence(ctx, signer, expectedSequence)
		if reconcileErr != nil {
			return nil, reconcileErr
		}
		if !ok {
			break
		}
		if moved {
			if txBytes, err = client.resignTransactionWithNewSequence(txBytes); err != nil {
				span.RecordError(fmt.Errorf("txclient/submitToSingleConnection: rebroadcast error: %w", err))
				return nil, err
			}
		}
		span.AddEvent("txclient/submitToSingleConnection: rebroadcasting tx after sequence mismatch")
		resp, err = client.sendTxToConnection(ctx, client.conns[0], txBytes)
	}
	if err != nil {
		return nil, err
	}
	// Save the sequence, signer and txBytes of the in the local txTracker
	// before the sequence is incremented
	client.trackTransaction(signer, resp.TxHash, txBytes)

	// Increment sequence after successful submission
	if err := client.signer.IncrementSequence(signer); err != nil {
		return nil, fmt.Errorf("error incrementing sequence: %w", err)
	}

	return resp, nil
}

// sendTxToConnection broadcasts a transaction to the chain and returns the response.
func (client *TxClient) sendTxToConnection(ctx context.Context, conn *grpc.ClientConn, txBytes []byte) (*sdktypes.TxResponse, error) {
	span := trace.SpanFromContext(ctx)

	resp, err := sdktx.NewServiceClient(conn).BroadcastTx(
		ctx,
		&sdktx.BroadcastTxRequest{
			Mode:    sdktx.BroadcastMode_BROADCAST_MODE_SYNC,
			TxBytes: txBytes,
		},
	)
	if err != nil {
		span.RecordError(fmt.Errorf("txclient/broadcastTx: broadcast error: %w", err))
		return nil, err
	}
	if resp.TxResponse.Code != abci.CodeTypeOK {
		broadcastTxErr := &BroadcastTxError{
			TxHash:    resp.TxResponse.TxHash,
			Code:      resp.TxResponse.Code,
			ErrorLog:  resp.TxResponse.RawLog,
			Codespace: resp.TxResponse.Codespace,
		}
		return nil, broadcastTxErr
	}

	return resp.TxResponse, nil
}

// resignTransactionWithNewSequence creates a new transaction with updated sequence from existing tx bytes
func (client *TxClient) resignTransactionWithNewSequence(txBytes []byte) ([]byte, error) {
	blobTx, isBlobTx, err := blobtx.UnmarshalBlobTx(txBytes)
	if isBlobTx && err != nil {
		return nil, err
	}
	if isBlobTx {
		txBytes = blobTx.Tx
	}
	tx, err := client.signer.DecodeTx(txBytes)
	if err != nil {
		return nil, err
	}
	txBuilder, err := client.signer.txBuilder(tx.GetMsgs(), []TxOption{}...)
	if err != nil {
		return nil, err
	}
	if err := txBuilder.SetMsgs(tx.GetMsgs()...); err != nil {
		return nil, err
	}
	if granter := tx.FeeGranter(); granter != nil {
		txBuilder.SetFeeGranter(granter)
	}
	if payer := tx.FeePayer(); payer != nil {
		txBuilder.SetFeePayer(payer)
	}
	if memo := tx.GetMemo(); memo != "" {
		txBuilder.SetMemo(memo)
	}
	if fee := tx.GetFee(); fee != nil {
		txBuilder.SetFeeAmount(fee)
	}
	if gas := tx.GetGas(); gas > 0 {
		txBuilder.SetGasLimit(gas)
	}
	if timeoutHeight := tx.GetTimeoutHeight(); timeoutHeight > 0 {
		txBuilder.SetTimeoutHeight(timeoutHeight)
	}

	_, _, err = client.signer.signTransaction(txBuilder)
	if err != nil {
		return nil, fmt.Errorf("resigning transaction: %w", err)
	}

	newTxBytes, err := client.signer.EncodeTx(txBuilder.GetTx())
	if err != nil {
		return nil, err
	}

	// Rewrap the blob tx if it was originally a blob tx
	if isBlobTx {
		newTxBytes, err = blobtx.MarshalBlobTx(newTxBytes, blobTx.Blobs...)
		if err != nil {
			return nil, err
		}
	}

	return newTxBytes, nil
}

// submitToMultipleConnections submits the transaction to multiple connections concurrently
// and returns the response from the first successful submission.
func (client *TxClient) submitToMultipleConnections(ctx context.Context, txBytes []byte, signer string) (*sdktypes.TxResponse, error) {
	span := trace.SpanFromContext(ctx)

	respCh := make(chan *sdktypes.TxResponse, 1)
	errCh := make(chan error, len(client.conns))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(len(client.conns))

	for _, conn := range client.conns {
		go func(conn *grpc.ClientConn) {
			defer wg.Done()

			resp, err := client.sendTxToConnection(ctx, conn, txBytes)
			if err != nil {
				errCh <- err
				return
			}

			// On first successful response, send it and cancel others
			select {
			case respCh <- resp:
				span.AddEvent("txclient/broadcastMulti: successful broadcast",
					trace.WithAttributes(attribute.String("endpoint", conn.Target())),
				)
				cancel()
			case <-ctx.Done():
			}
		}(conn)
	}

	// Wait for all attempts to finish
	wg.Wait()
	close(respCh)
	close(errCh)

	// Return first successful response, if any
	if resp, ok := <-respCh; ok && resp != nil {
		client.trackTransaction(signer, resp.TxHash, txBytes)

		if err := client.signer.IncrementSequence(signer); err != nil {
			return nil, fmt.Errorf("increment sequencing: %w", err)
		}
		return resp, nil
	}

	// Otherwise, return the first error encountered
	errs := make([]error, 0, len(errCh))
	for err := range errCh {
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

// canSignAt reports whether signer may sign a new transaction at sequence. A new transaction at the sequence
// of the highest pruned one conflicts with it, so at most one executes. One below that sequence would let a
// pruned transaction above it execute as well. The caller must hold the mutex.
func (client *TxClient) canSignAt(signer string, sequence uint64) bool {
	return sequence+1 >= client.minSequence[signer]
}

// pruneTxTracker removes transactions from the local tx tracker that are older than 10 minutes. It records
// the highest sequence of a removed transaction that can still execute, see canSignAt.
func (client *TxClient) pruneTxTracker() {
	for hash, txInfo := range client.txTracker {
		if time.Since(txInfo.timestamp) >= txTrackerPruningInterval {
			if !txInfo.dead {
				client.minSequence[txInfo.signer] = max(client.minSequence[txInfo.signer], txInfo.sequence+1)
			}
			delete(client.txTracker, hash)
		}
	}
}

// ConfirmTx periodically pings the provided node for the commitment of a transaction by its
// hash. It will continually loop until the context is cancelled, the tx is found or an error
// is encountered.
//
// Only an ExecutionError and a "rejected by the node" error are final: the latter is returned once the
// timeout height has passed or the committed sequence is above the transaction's. After any other error, such
// as ErrTxNotFinal, the signed bytes can still be committed later. To sign the same messages again safely,
// use SetTimeoutHeight and wait for that height.
func (client *TxClient) ConfirmTx(ctx context.Context, txHash string) (*TxResponse, error) {
	span := trace.SpanFromContext(ctx)

	txClient := tx.NewTxClient(client.conns[0])

	pollTicker := time.NewTicker(client.pollTime)
	defer pollTicker.Stop()
	var evictedAt time.Time

	for {
		span.AddEvent("txclient/ConfirmTx: polling for TxStatus")
		resp, err := txClient.TxStatus(ctx, &tx.TxStatusRequest{TxId: txHash})
		if err != nil {
			return nil, err
		}

		if result, err := client.checkTxStatus(ctx, txHash, resp, &evictedAt); result != nil || err != nil {
			return result, err
		}

		// Single ticker wait point for all continuing cases
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pollTicker.C:
			continue
		}
	}
}

// checkTxStatus acts on one status of txHash and returns a result once the
// transaction is final. evictedAt records when eviction recovery started and is
// carried across calls. It is shared by ConfirmTx and ConfirmTxSubscription.
func (client *TxClient) checkTxStatus(ctx context.Context, txHash string, resp *tx.TxStatusResponse, evictedAt *time.Time) (*TxResponse, error) {
	span := trace.SpanFromContext(ctx)
	if !evictedAt.IsZero() {
		if time.Since(*evictedAt) > client.evictionPollTimeout {
			return nil, fmt.Errorf("eviction poll timeout: transaction %s was evicted: %w", txHash, ErrTxNotFinal)
		}
	}

	switch resp.Status {
	case core.TxStatusPending:
		span.AddEvent("txclient/ConfirmTx: transaction pending")
		// Continue polling if the transaction is still pending
	case core.TxStatusCommitted:
		span.AddEvent("txclient/ConfirmTx: transaction committed", trace.WithAttributes(
			attribute.Int("resp_code", int(resp.ExecutionCode)),
		))
		if resp.ExecutionCode != abci.CodeTypeOK {
			span.RecordError(fmt.Errorf("txclient/ConfirmTx: execution error: %s", resp.Error))
			client.deleteFromTxTracker(txHash)
			return nil, client.buildExecutionError(txHash, resp)
		}

		span.AddEvent("txclient/ConfirmTx: transaction confirmed successfully")
		client.deleteFromTxTracker(txHash)
		return client.buildTxResponse(txHash, resp), nil
	case core.TxStatusEvicted:
		_, _, txBytes, exists := client.GetTxFromTxTracker(txHash)
		if !exists {
			return nil, fmt.Errorf("tx: %s not found in txTracker; likely failed during broadcast", txHash)
		}

		if !evictedAt.IsZero() {
			// Eviction timer is running, no need to resubmit again
			span.AddEvent("txclient/ConfirmTx: eviction timer already running")
			break
		}

		span.AddEvent("txclient/ConfirmTx: transaction evicted, attempting resubmission", trace.WithAttributes(
			attribute.String("tx_hash", txHash),
		))

		// If we're not already tracking eviction timeout, try to resubmit
		_, err := client.sendTxToConnection(ctx, client.conns[0], txBytes)
		if err != nil {
			// Check if the error is a broadcast tx error
			_, ok := err.(*BroadcastTxError)
			if !ok {
				return nil, err
			}
			// Start eviction timeout timer on any broadcast error during resubmission
			span.AddEvent("txclient/ConfirmTx: starting eviction timer for broadcast error")
			*evictedAt = time.Now()
		}
		span.AddEvent("txclient/ConfirmTx: transaction resubmitted successfully after eviction")
	case core.TxStatusRejected:
		span.RecordError(fmt.Errorf("txclient/ConfirmTx: transaction rejected: %s", resp.Error))
		final, err := client.settleRejected(ctx, txHash, resp)
		if err != nil {
			return nil, err
		}
		if !final {
			span.AddEvent("txclient/ConfirmTx: rejected transaction resubmitted")
			break
		}
		return nil, fmt.Errorf("tx with hash %s was rejected by the node with execution code: %d and log: %s", txHash, resp.ExecutionCode, resp.Error)
	default:
		span.RecordError(fmt.Errorf("txclient/ConfirmTx: unknown tx status for tx: %s", txHash))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A tx this client broadcast stays tracked: the node only lost sight of it.
		if _, _, _, tracked := client.GetTxFromTxTracker(txHash); tracked {
			return nil, fmt.Errorf("transaction with hash %s not found: %w", txHash, ErrTxNotFinal)
		}
		return nil, fmt.Errorf("transaction with hash %s not found", txHash)
	}

	return nil, nil
}

// settleRejected acts on a transaction the node dropped at recheck. It sends the original bytes again, after
// the tracked transactions below it if it was dropped for its sequence, and keeps it tracked unless that
// shows it is dead. final reports that it is dead and forgotten; the local sequence then goes back to its
// sequence, or to the higher committed sequence, unless a tracked transaction above it can still execute.
func (client *TxClient) settleRejected(ctx context.Context, txHash string, resp *tx.TxStatusResponse) (final bool, err error) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	info, exists := client.txTracker[txHash]
	if !exists {
		return false, fmt.Errorf("tx: %s not found in tx client txTracker; likely failed during broadcast", txHash)
	}
	sequence := info.sequence
	if !info.dead {
		from := info.sequence
		if apperrors.IsNonceMismatchCode(resp.ExecutionCode) {
			// The log can be stale, so it only bounds the sequences to resubmit.
			if expected, err := apperrors.ParseExpectedSequence(resp.Error); err == nil {
				from = min(expected, from)
			}
		}
		_, blocked, committed, err := client.resubmitTracked(ctx, info.signer, from, info.sequence)
		if err != nil {
			return false, err
		}
		sequence = max(sequence, committed)
		if info = client.txTracker[txHash]; !info.dead {
			if len(blocked) > 0 {
				return false, fmt.Errorf("tx %s at sequence %d left the mempool with code %d and log %q: %w", txHash, info.sequence, resp.ExecutionCode, resp.Error, ErrTxNotFinal)
			}
			return false, nil
		}
	}
	rollback := client.canSignAt(info.signer, sequence)
	for _, other := range client.txTracker {
		if other.signer == info.signer && !other.dead && other.sequence > info.sequence {
			rollback = false
			break
		}
	}
	if rollback {
		if err := client.signer.SetSequence(info.signer, sequence); err != nil {
			return false, fmt.Errorf("setting sequence: %w", err)
		}
	}
	delete(client.txTracker, txHash)
	return true, nil
}

func extractSequenceError(fullError string) string {
	start := strings.Index(fullError, "account sequence mismatch")
	if start == -1 {
		return fullError
	}
	s := fullError[start:]
	if cut, _, ok := strings.Cut(s, " error estimating gas"); ok {
		return cut
	}
	return s
}

// deleteFromTxTracker safely deletes a transaction from the local tx tracker.
func (client *TxClient) deleteFromTxTracker(txHash string) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	delete(client.txTracker, txHash)
}

// EstimateGasPriceAndUsage returns the estimated gas price based on the provided priority,
// and also the gas limit/used for the provided transaction.
// The gas limit is calculated by simulating the transaction and then calculating the amount of gas that was consumed during execution.
func (client *TxClient) EstimateGasPriceAndUsage(
	ctx context.Context,
	msgs []sdktypes.Msg,
	priority gasestimation.TxPriority,
	opts ...TxOption,
) (gasPrice float64, gasUsed uint64, err error) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	return client.estimateGasPriceAndUsage(ctx, msgs, priority, opts...)
}

// estimateGasPriceAndUsage is EstimateGasPriceAndUsage for callers that hold the mutex.
func (client *TxClient) estimateGasPriceAndUsage(ctx context.Context, msgs []sdktypes.Msg, priority gasestimation.TxPriority, opts ...TxOption) (gasPrice float64, gasUsed uint64, err error) {
	txBuilder, err := client.signer.txBuilder(msgs, opts...)
	if err != nil {
		return 0, 0, err
	}

	// add at least 1utia as fee to builder as it affects gas calculation.
	txBuilder.SetFeeAmount(sdktypes.NewCoins(sdktypes.NewCoin(appconsts.BondDenom, sdkmath.NewInt(1))))

	_, _, err = client.signer.signTransaction(txBuilder)
	if err != nil {
		return 0, 0, err
	}
	txBytes, err := client.signer.EncodeTx(txBuilder.GetTx())
	if err != nil {
		return 0, 0, err
	}

	span := trace.SpanFromContext(ctx)

	var resp *gasestimation.EstimateGasPriceAndUsageResponse
	for retry := 0; ; retry++ {
		resp, err = client.gasEstimationClient.EstimateGasPriceAndUsage(ctx, &gasestimation.EstimateGasPriceAndUsageRequest{
			TxPriority: priority,
			TxBytes:    txBytes,
		})
		if err == nil {
			break
		}
		if retry >= maxSequenceRetries {
			return 0, 0, asSequenceMismatch(err)
		}
		if ok, err := client.handleSequenceMismatch(ctx, err, txBuilder); !ok {
			return 0, 0, err
		}

		_, _, err = client.signer.signTransaction(txBuilder)
		if err != nil {
			return 0, 0, fmt.Errorf("re-signing with corrected sequence: %w",
				err)
		}

		txBytes, err = client.signer.EncodeTx(txBuilder.GetTx())
		if err != nil {
			return 0, 0, fmt.Errorf("re-encoding tx: %w", err)
		}
	}

	span.AddEvent("txclient/EstimateGasPriceAndUsage: estimation successful", trace.WithAttributes(
		attribute.Int64("gas_used", int64(resp.EstimatedGasUsed)),
		attribute.Int64("gas_price", int64(resp.EstimatedGasPrice)),
	))

	return resp.EstimatedGasPrice, resp.EstimatedGasUsed, nil
}

// EstimateGasPrice calls the gas estimation endpoint to return the estimated gas price based on priority.
func (client *TxClient) EstimateGasPrice(ctx context.Context, priority gasestimation.TxPriority) (float64, error) {
	resp, err := client.gasEstimationClient.EstimateGasPrice(ctx, &gasestimation.EstimateGasPriceRequest{
		TxPriority: priority,
	})
	if err != nil {
		return 0, err
	}

	span := trace.SpanFromContext(ctx)
	span.AddEvent("txclient/EstimateGasPrice: estimation successful",
		trace.WithAttributes(attribute.Int64("gas_price", int64(resp.EstimatedGasPrice))),
	)

	return resp.EstimatedGasPrice, nil
}

// estimateGas returns an estimate for the gas used by this tx.
func (client *TxClient) estimateGas(ctx context.Context, txBuilder client.TxBuilder) (uint64, error) {
	_, _, err := client.signer.signTransaction(txBuilder)
	if err != nil {
		return 0, err
	}
	txBytes, err := client.signer.EncodeTx(txBuilder.GetTx())
	if err != nil {
		return 0, err
	}
	resp, err := client.gasEstimationClient.EstimateGasPriceAndUsage(ctx, &gasestimation.EstimateGasPriceAndUsageRequest{TxBytes: txBytes})
	if err != nil {
		return 0, err
	}

	gasLimit := resp.EstimatedGasUsed

	span := trace.SpanFromContext(ctx)
	span.AddEvent("txclient/estimateGas: estimation successful",
		trace.WithAttributes(attribute.Int64("gas_used", int64(gasLimit))),
	)

	return gasLimit, nil
}

// Account returns an account of the signer from the key name.
// Thread-safe.
func (client *TxClient) Account(name string) *Account {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	acc, exists := client.signer.accounts[name]
	if !exists {
		return nil
	}
	return acc.Copy()
}

// AccountByAddress retrieves the Account associated with the specified address.
// returns nil if the account is not loaded or if an error occurred while loading.
func (client *TxClient) AccountByAddress(ctx context.Context, address sdktypes.AccAddress) *Account {
	client.mtx.Lock()
	defer client.mtx.Unlock()

	span := trace.SpanFromContext(ctx)

	accountName := client.signer.accountNameByAddress(address)
	if accountName == "" {
		span.AddEvent(
			fmt.Sprintf("txclient/AccountByAddress: account not found for address: %s", address.String()),
		)
		return nil
	}

	if err := client.checkAccountLoaded(ctx, accountName); err != nil {
		span.RecordError(fmt.Errorf("txclient/AccountByAddress: checking account loaded error: %w", err))
		return nil
	}

	return client.signer.AccountByAddress(address)
}

func (client *TxClient) DefaultAddress() sdktypes.AccAddress {
	return client.defaultAddress
}

func (client *TxClient) DefaultAccountName() string { return client.defaultAccount }

// GRPCConn returns the client's primary gRPC connection. It is exposed so
// callers can issue module queries over the same endpoint the client submits
// transactions to (e.g. the fibre escrow balance query).
func (client *TxClient) GRPCConn() *grpc.ClientConn { return client.conns[0] }

func (client *TxClient) checkAccountLoaded(ctx context.Context, account string) error {
	if _, exists := client.signer.accounts[account]; exists {
		return nil
	}
	record, err := client.signer.keys.Key(account)
	if err != nil {
		return fmt.Errorf("trying to find account %s on keyring: %w", account, err)
	}
	addr, err := record.GetAddress()
	if err != nil {
		return fmt.Errorf("retrieving address from keyring: %w", err)
	}
	// FIXME: have a less trusting way of getting the account number and sequence
	accNum, sequence, err := QueryAccount(ctx, client.conns[0], client.registry, addr)
	if err != nil {
		return fmt.Errorf("querying account %s: %w", account, err)
	}
	return client.signer.AddAccount(NewAccount(account, accNum, sequence))
}

func (client *TxClient) getAccountNameFromMsgs(msgs []sdktypes.Msg) (string, error) {
	var addr sdktypes.AccAddress
	for _, msg := range msgs {
		signers, _, err := client.cdc.GetMsgV1Signers(msg)
		if err != nil {
			return "", fmt.Errorf("getting signers from message: %w", err)
		}
		if len(signers) != 1 {
			return "", fmt.Errorf("only one signer per transaction supported, got %d", len(signers))
		}
		if addr == nil {
			addr = signers[0]
		}
		if !bytes.Equal(addr, signers[0]) {
			return "", errors.New("not supported: got two different signers across multiple messages")
		}
	}
	record, err := client.signer.keys.KeyByAddress(addr)
	if err != nil {
		return "", err
	}
	return record.Name, nil
}

// trackTransaction tracks a transaction without acquiring the mutex.
// This should only be called when the caller already holds the mutex.
func (client *TxClient) trackTransaction(signer, txHash string, txBytes []byte) {
	sequence := client.signer.Account(signer).Sequence()
	client.txTracker[txHash] = txInfo{
		sequence:  sequence,
		signer:    signer,
		timestamp: time.Now(),
		txBytes:   txBytes,
	}
}

// GetTxFromTxTracker gets transaction info from the tx client's local tx tracker by its hash
func (client *TxClient) GetTxFromTxTracker(hash string) (sequence uint64, signer string, txBytes []byte, exists bool) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	txInfo, exists := client.txTracker[hash]
	return txInfo.sequence, txInfo.signer, txInfo.txBytes, exists
}

// Signer exposes the tx clients underlying signer
func (client *TxClient) Signer() *Signer {
	return client.signer
}

// StartTxQueueForTest starts the tx queue for testing purposes.
// This function is only intended for use in tests.
func (client *TxClient) StartTxQueueForTest(ctx context.Context) error {
	if client.txQueue == nil {
		return nil
	}
	return client.txQueue.start(ctx)
}

// StopTxQueueForTest stops the tx queue for testing purposes.
// This function is only intended for use in tests.
func (client *TxClient) StopTxQueueForTest() {
	if client.txQueue != nil {
		client.txQueue.stop()
	}
}

// IsTxQueueStartedForTest returns whether the tx queue is started, for testing purposes.
// This function is only intended for use in tests.
func (client *TxClient) IsTxQueueStartedForTest() bool {
	if client.txQueue == nil {
		return false
	}
	return client.txQueue.isStarted()
}

// TxQueueWorkerCount returns the number of workers in the tx queue
func (client *TxClient) TxQueueWorkerCount() int {
	if client.txQueue == nil {
		return 0
	}
	return len(client.txQueue.workers)
}

// TxQueueWorkerAddress returns the address for the worker at the given index
func (client *TxClient) TxQueueWorkerAddress(index int) string {
	if client.txQueue == nil || index < 0 || index >= len(client.txQueue.workers) {
		return ""
	}
	return client.txQueue.workers[index].address
}

// TxQueueWorkerAccountName returns the account name for the worker at the given index
func (client *TxClient) TxQueueWorkerAccountName(index int) string {
	if client.txQueue == nil || index < 0 || index >= len(client.txQueue.workers) {
		return ""
	}
	return client.txQueue.workers[index].accountName
}

// QueryMinimumGasPrice queries both the nodes local and network wide
// minimum gas prices, returning the maximum of the two.
func QueryMinimumGasPrice(ctx context.Context, grpcConn *grpc.ClientConn) (float64, error) {
	cfgRsp, err := nodeservice.NewServiceClient(grpcConn).Config(ctx, &nodeservice.ConfigRequest{})
	if err != nil {
		return 0, err
	}

	localMinCoins, err := sdktypes.ParseDecCoins(cfgRsp.MinimumGasPrice)
	if err != nil {
		return 0, err
	}
	localMinPrice := localMinCoins.AmountOf(params.BondDenom).MustFloat64()

	networkMinPrice, err := QueryNetworkMinGasPrice(ctx, grpcConn)
	if err != nil {
		// v1 nodes don't serve x/minfee so use the local price only.
		if status.Code(err) == codes.Unimplemented {
			return localMinPrice, nil
		}
		return 0, err
	}

	// return the highest value of the two
	return max(localMinPrice, networkMinPrice), nil
}

func QueryNetworkMinGasPrice(ctx context.Context, grpcConn *grpc.ClientConn) (float64, error) {
	// NOTE: that we don't prove that this is the correct value
	resp, err := minfeetypes.NewQueryClient(grpcConn).NetworkMinGasPrice(ctx, &minfeetypes.QueryNetworkMinGasPrice{})
	if err != nil {
		return 0, fmt.Errorf("querying network min gas price: %w", err)
	}
	return resp.NetworkMinGasPrice.Float64()
}
