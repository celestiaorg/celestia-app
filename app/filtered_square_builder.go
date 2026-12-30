package app

import (
	"fmt"

	errorsmod "cosmossdk.io/errors"
	"cosmossdk.io/log"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	square "github.com/celestiaorg/go-square/v4"
	"github.com/celestiaorg/go-square/v4/tx"
	tmbytes "github.com/cometbft/cometbft/libs/bytes"
	coretypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/telemetry"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// FilteredSquareBuilder filters txs and blobs using a copy of the state and tx validity
// rules before adding it the square.
type FilteredSquareBuilder struct {
	handler   sdk.AnteHandler
	msgRouter baseapp.MessageRouter
	txConfig  client.TxConfig
	chanKeep  channelKeeper
	builder   *square.Builder
	// validateBlobTx, when set, drops blob txs it returns an error for.
	validateBlobTx func(*tx.BlobTx) (bool, error)
}

func NewFilteredSquareBuilder(
	handler sdk.AnteHandler,
	msgRouter baseapp.MessageRouter,
	txConfig client.TxConfig,
	chanKeep channelKeeper,
	maxSquareSize,
	subtreeRootThreshold int,
) (*FilteredSquareBuilder, error) {
	builder, err := square.NewBuilder(maxSquareSize, subtreeRootThreshold)
	if err != nil {
		return nil, err
	}
	return &FilteredSquareBuilder{
		handler:   handler,
		msgRouter: msgRouter,
		txConfig:  txConfig,
		chanKeep:  chanKeep,
		builder:   builder,
	}, nil
}

func (fsb *FilteredSquareBuilder) Build() (square.Square, error) {
	return fsb.builder.Export()
}

func (fsb *FilteredSquareBuilder) Builder() *square.Builder {
	return fsb.builder
}

func (fsb *FilteredSquareBuilder) Fill(ctx sdk.Context, txs [][]byte, maxTxBytes int64) [][]byte {
	logger := ctx.Logger().With("app/filtered-square-builder")

	// Drop any txs whose cumulative on-wire size would exceed maxTxBytes.
	// Required because the data square can be configured larger than
	// block.MaxBytes.
	//
	// Size each tx by its protobuf-framed length (tag + length prefix + bytes),
	// matching how CometBFT validates the returned list. Raw len(tx) under-counts
	// the framing, so a list that fits here could still be rejected by Core. The
	// kept list is a subset of what's admitted here, so the bound carries over.
	//
	// A non-positive maxTxBytes means "no limit" — CometBFT always sets a
	// positive value in production, but some tests construct requests
	// directly and leave it at zero.
	filteredByMaxBytes := txs
	if maxTxBytes > 0 {
		var currentTxBytes int64
		filteredByMaxBytes = make([][]byte, 0, len(txs))
		for _, tx := range txs {
			txProtoSize := coretypes.ComputeProtoSizeForTxs([]coretypes.Tx{tx})
			if currentTxBytes+txProtoSize > maxTxBytes {
				logger.Debug("skipping tx because it was too large to fit in the block", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()))
				continue
			}
			currentTxBytes += txProtoSize
			filteredByMaxBytes = append(filteredByMaxBytes, tx)
		}
	}

	// note that there is an additional filter step for tx size of raw txs here
	normalTxs, blobTxs, rawBlobTxs, payForFibreTxs := separateTxs(logger, fsb.txConfig, filteredByMaxBytes)
	dec := recoverTxDecoder(logger.Error, fsb.txConfig.TxDecoder())

	var (
		sdkMessageCount = 0
		zkProofMsgCount = 0
		pfbMessageCount = 0
		n               = 0
		m               = 0
	)

	for _, tx := range normalTxs {
		sdkTx, err := dec(tx)
		if err != nil {
			logger.Error("decoding already checked transaction", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			continue
		}

		// Set the tx size on the context before calling the AnteHandler
		ctx = ctx.WithTxBytes(tx)

		// Proposal policy only, mirroring CheckTx: ProcessProposal does not
		// apply this bound, so blocks that include such a tx stay valid.
		if err := validateModuleQuerySafeRequests(sdkTx); err != nil {
			logger.Debug("skipping tx with too many MsgModuleQuerySafe requests", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			continue
		}
		if err := validateDeterministicMsgs(sdkTx); err != nil {
			logger.Debug("skipping tx with a message that may execute differently across builds", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			continue
		}
		if err := validateNoGovZKISMMsgs(sdkTx); err != nil {
			logger.Debug("skipping tx with a zkism message inside a proposal", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			continue
		}

		msgTypes := msgTypes(sdkTx)
		execMsgCount := countExecutableMsgs(ctx, fsb.chanKeep, sdkTx.GetMsgs())
		if sdkMessageCount+execMsgCount > appconsts.MaxSDKMessages {
			logger.Debug("skipping tx because the max SDK message count was reached", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()))
			continue
		}
		// Proposal policy only: ProcessProposal does not limit ZK proof messages.
		zkProofCount := countZKProofMsgs(sdkTx.GetMsgs())
		if zkProofMsgCount+zkProofCount > appconsts.MaxZKProofMessages {
			logger.Debug("skipping tx because the max ZK proof message count was reached", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()))
			continue
		}
		// Proposal policy only, mirroring CheckTx.
		if err := validateSDKMessageGas(sdkTx, execMsgCount); err != nil {
			logger.Debug("skipping tx whose gas limit does not cover its SDK messages", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			continue
		}

		if !fsb.builder.AppendTx(tx) {
			logger.Debug("skipping tx because it was too large to fit in the square", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()))
			continue
		}

		// Branch the state per tx so a rejected tx leaves no partial writes
		// behind for the txs that follow it.
		txCtx, commit := ctx.CacheContext()
		txCtx, err = fsb.runAnteHandler(txCtx, sdkTx)
		// either the transaction is invalid (ie incorrect nonce) and we
		// simply want to remove this tx, or runAnteHandler recovered a panic
		// from one of the anteHandlers, which is logged.
		if err != nil {
			logger.Error(
				"filtering already checked transaction",
				"tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()),
				"error", err,
				"msgs", msgTypes,
			)
			telemetry.IncrCounter(1, "prepare_proposal", "invalid_std_txs")
			err = fsb.builder.RevertLastTx()
			if err != nil {
				logger.Error("reverting last transaction", "error", err)
			}
			continue
		}
		commit()
		ctx = txCtx.WithMultiStore(ctx.MultiStore()).WithEventManager(ctx.EventManager())

		// Replay fibre escrow effects (e.g. a timeout debit) so later pay-for-fibre
		// settlement sees the same balance it will in FinalizeBlock. A failed
		// message keeps the tx (gas only), so ignore the error.
		if containsFibreStateMsg(sdkTx) {
			if err := executeTxMsgs(ctx, sdkTx, fsb.msgRouter); err != nil {
				logger.Debug("fibre state msg did not settle in proposal; keeping tx", "tx", tmbytes.HexBytes(coretypes.Tx(tx).Hash()), "error", err)
			}
		}

		sdkMessageCount += execMsgCount
		zkProofMsgCount += zkProofCount
		normalTxs[n] = tx
		n++
	}

	for i, tx := range blobTxs {
		sdkTx, err := dec(tx.Tx)
		if err != nil {
			logger.Error("decoding already checked blob transaction", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()), "error", err)
			continue
		}

		// Set the tx size on the context before calling the AnteHandler
		ctx = ctx.WithTxBytes(tx.Tx)

		if pfbMessageCount+len(sdkTx.GetMsgs()) > appconsts.MaxPFBMessages {
			logger.Debug("skipping blob tx because the max pfb message count was reached", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()))
			continue
		}

		if fsb.validateBlobTx != nil {
			if _, err := fsb.validateBlobTx(tx); err != nil {
				logger.Error("dropping invalid blob tx", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()), "error", err)
				continue
			}
		}

		ok, err := fsb.builder.AppendBlobTx(tx)
		if err != nil {
			logger.Debug("skipping blob tx due to error", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()), "err", err)
			continue
		}
		if !ok {
			logger.Debug("skipping tx because it was too large to fit in the square", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()))
			continue
		}

		txCtx, commit := ctx.CacheContext()
		txCtx, err = fsb.runAnteHandler(txCtx, sdkTx)
		// either the transaction is invalid (ie incorrect nonce) and we
		// simply want to remove this tx, or runAnteHandler recovered a panic
		// from one of the anteHandlers, which is logged.
		if err != nil {
			logger.Error(
				"filtering already checked blob transaction", "tx", tmbytes.HexBytes(coretypes.Tx(tx.Tx).Hash()), "error", err,
			)
			telemetry.IncrCounter(1, "prepare_proposal", "invalid_blob_txs")
			err = fsb.builder.RevertLastBlobTx()
			if err != nil {
				logger.Error("reverting last blob transaction failed", "error", err)
			}
			continue
		}
		commit()
		ctx = txCtx.WithMultiStore(ctx.MultiStore()).WithEventManager(ctx.EventManager())

		pfbMessageCount += len(sdkTx.GetMsgs())
		rawBlobTxs[m] = rawBlobTxs[i]
		m++
	}

	fibreTxs := processFibreTxsForSquare(fsb, ctx, payForFibreTxs)

	kept := make([][]byte, 0, n+m+len(fibreTxs))
	kept = append(kept, normalTxs[:n]...)
	// separateTxs only keeps canonically encoded blob txs, so the raw bytes
	// are identical to re-marshaling the decoded blob txs and can be reused.
	kept = append(kept, rawBlobTxs[:m]...)
	kept = append(kept, fibreTxs...)
	return kept
}

// runAnteHandler runs the ante handler and returns any panic as an error.
// Callers commit their per-tx CacheContext only on success, discarding writes on failure.
func (fsb *FilteredSquareBuilder) runAnteHandler(ctx sdk.Context, sdkTx sdk.Tx) (newCtx sdk.Context, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errorsmod.Wrap(sdkerrors.ErrPanic, fmt.Sprintf("ante handler: %v", r))
		}
	}()
	return fsb.handler(ctx, sdkTx, false)
}

// recoverTxDecoder wraps dec so a decoder panic (e.g. UnpackInterfaces on a
// malformed message) is returned as an error, and the caller drops the tx
// like any other tx that fails to decode. The panic is counted and passed to
// logPanic (e.g. logger.Error) so a decoder regression stays visible.
func recoverTxDecoder(logPanic func(msg string, keyVals ...any), dec sdk.TxDecoder) sdk.TxDecoder {
	return func(txBytes []byte) (sdkTx sdk.Tx, err error) {
		defer func() {
			if r := recover(); r != nil {
				logPanic("recovered a panic in the tx decoder", "tx", lazyTxHash(txBytes), "panic", fmt.Sprint(r))
				telemetry.IncrCounter(1, "tx_decoder", "recovered_panics")
				sdkTx = nil
				err = errorsmod.Wrap(sdkerrors.ErrPanic, fmt.Sprintf("tx decoder: %v", r))
			}
		}()
		return dec(txBytes)
	}
}

func msgTypes(sdkTx sdk.Tx) []string {
	msgs := sdkTx.GetMsgs()
	msgNames := make([]string, len(msgs))
	for i, msg := range msgs {
		msgNames[i] = sdk.MsgTypeURL(msg)
	}
	return msgNames
}

// separateTxs decodes raw tendermint txs into normal, blob, and pay-for-fibre txs.
// This function filters out:
//   - transactions that exceed MaxTxSize
//   - transactions that fail SDK decoding
//   - non-blob transactions containing MsgPayForBlobs
//   - transactions containing MsgPayForFibre mixed with other messages
//   - transactions containing more than one MsgPayForFibre
//   - transactions whose payment promise fails stateless validation
func separateTxs(logger log.Logger, txConfig client.TxConfig, rawTxs [][]byte) (normalTxs [][]byte, blobTxs []*tx.BlobTx, rawBlobTxs [][]byte, payForFibreTxs [][]byte) {
	normalTxs = make([][]byte, 0, len(rawTxs))
	blobTxs = make([]*tx.BlobTx, 0, len(rawTxs))
	rawBlobTxs = make([][]byte, 0, len(rawTxs))
	payForFibreTxs = make([][]byte, 0, len(rawTxs))
	dec := recoverTxDecoder(logger.Error, txConfig.TxDecoder())

	for _, rawTx := range rawTxs {
		// this check in theory shouldn't get hit, as txs should be filtered
		// in CheckTx. However in tests we're inserting too large of txs
		// therefore also filter here.
		if len(rawTx) > appconsts.MaxTxSize {
			continue
		}

		bTx, isBlob, err := tx.UnmarshalBlobTx(rawTx)
		if isBlob {
			if err != nil {
				// Drop malformed blob txs. Matches ProcessProposalHandler.
				// CheckTx should have rejected this; reaching here indicates a
				// regression so log + count it for visibility.
				logger.Error("dropping malformed blob tx", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()), "err", err)
				telemetry.IncrCounter(1, "prepare_proposal", "malformed_blob_txs")
				continue
			}
			blobTxs = append(blobTxs, bTx)
			rawBlobTxs = append(rawBlobTxs, rawTx)
			continue
		}

		sdkTx, err := dec(rawTx)
		if err != nil {
			// Skip txs that fail decoding. ProcessProposal rejects
			// undecodable txs, so there is no reason to include them.
			continue
		}

		if _, has := hasPFB(sdkTx.GetMsgs()); has {
			// ProcessProposal rejects non-blob txs that contain a PFB.
			continue
		}

		if countMsgPayForFibre(sdkTx) > 0 {
			// Reuse the predicate ProcessProposal enforces so a proposer never
			// builds a block its own ProcessProposal would reject.
			if err := validatePayForFibreTxShape(sdkTx); err != nil {
				logger.Debug("dropping invalid pay-for-fibre tx", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()), "err", err)
				continue
			}
			payForFibreTxs = append(payForFibreTxs, rawTx)
			continue
		}

		normalTxs = append(normalTxs, rawTx)
	}
	return normalTxs, blobTxs, rawBlobTxs, payForFibreTxs
}

// countMsgPayForFibre returns the number of MsgPayForFibre messages in a transaction.
func countMsgPayForFibre(sdkTx sdk.Tx) int {
	count := 0
	for _, msg := range sdkTx.GetMsgs() {
		if _, ok := msg.(*fibretypes.MsgPayForFibre); ok {
			count++
		}
	}
	return count
}

// processFibreTxsForSquare processes pay-for-fibre transactions: synthesize
// system blob, validate, append to builder. Returns the raw tx bytes of
// accepted fibre txs.
func processFibreTxsForSquare(fsb *FilteredSquareBuilder, ctx sdk.Context, payForFibreTxs [][]byte) [][]byte {
	logger := ctx.Logger().With("app/filtered-square-builder")
	dec := recoverTxDecoder(logger.Error, fsb.txConfig.TxDecoder())
	var pffMessageCount int
	fibreTxs := make([][]byte, 0, len(payForFibreTxs))

	for _, rawTx := range payForFibreTxs {
		// TryParseFibreTx parses the MsgPayForFibre proto fields and builds the system blob.
		// separateTxs guarantees rawTx contains exactly one MsgPayForFibre, so isFibreTx is always true.
		fibreTx, isFibreTx, err := fibretypes.TryParseFibreTx(rawTx)
		if err != nil {
			logger.Error("synthesizing fibre tx", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()), "error", err)
			continue
		}
		if !isFibreTx {
			logger.Error("expected pay-for-fibre tx", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()))
			continue
		}

		sdkTx, err := dec(rawTx)
		if err != nil {
			logger.Error("decoding pay-for-fibre transaction", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()), "error", err)
			continue
		}

		if pffMessageCount+len(sdkTx.GetMsgs()) > appconsts.MaxPayForFibreMessages {
			logger.Debug("skipping pay-for-fibre tx because the max PayForFibre message count was reached", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()))
			continue
		}

		// Branch the state per tx so a dropped tx leaves no partial writes
		// behind for the txs that follow it.
		txCtx, commit := ctx.CacheContext()
		txCtx = txCtx.WithTxBytes(rawTx)

		ok, err := fsb.builder.AppendFibreTx(fibreTx)
		if err != nil {
			logger.Error("appending pay-for-fibre transaction to builder", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()), "error", err)
			continue
		}
		if !ok {
			logger.Debug("skipping pay-for-fibre tx because it was too large to fit in the square", "tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()))
			continue
		}

		txCtx, err = fsb.runAnteHandler(txCtx, sdkTx)
		if err != nil {
			logger.Error(
				"filtering already checked pay-for-fibre transaction",
				"tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()),
				"error", err,
				"msgs", msgTypes(sdkTx),
			)
			telemetry.IncrCounter(1, "prepare_proposal", "invalid_pay_for_fibre_txs")
			if revertErr := fsb.builder.RevertLastPayForFibreTx(); revertErr != nil {
				logger.Error("reverting last pay-for-fibre transaction", "error", revertErr)
			}
			continue
		}

		// Settle the promise on the branch so later fibre txs are validated
		// against the escrow debit and processed-payment record it leaves
		// behind. A promise that cannot settle (overdraw, duplicate, out of
		// gas) would commit its blob to the square without payment in
		// FinalizeBlock, so drop the tx.
		if err := executeTxMsgs(txCtx, sdkTx, fsb.msgRouter); err != nil {
			logger.Error(
				"dropping pay-for-fibre tx: promise cannot settle on the proposal state (e.g. escrow overdrawn or promise already processed)",
				"tx", tmbytes.HexBytes(coretypes.Tx(rawTx).Hash()),
				"error", err,
			)
			telemetry.IncrCounter(1, "prepare_proposal", "unsettleable_pay_for_fibre_txs")
			if revertErr := fsb.builder.RevertLastPayForFibreTx(); revertErr != nil {
				logger.Error("reverting last pay-for-fibre transaction", "error", revertErr)
			}
			continue
		}
		commit()

		pffMessageCount += len(sdkTx.GetMsgs())
		fibreTxs = append(fibreTxs, rawTx)
	}

	return fibreTxs
}

// lazyTxHash hashes a tx only when a log line is written.
type lazyTxHash []byte

func (h lazyTxHash) String() string {
	return tmbytes.HexBytes(coretypes.Tx(h).Hash()).String()
}

func (h lazyTxHash) MarshalJSON() ([]byte, error) {
	return tmbytes.HexBytes(coretypes.Tx(h).Hash()).MarshalJSON()
}
