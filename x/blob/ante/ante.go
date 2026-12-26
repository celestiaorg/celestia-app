package ante

import (
	"cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/x/blob/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

// MinGasPFBDecorator helps to prevent a PFB from being included in a block
// but running out of gas in DeliverTx (effectively getting DA for free)
// This decorator should be run after any decorator that consumes gas.
type MinGasPFBDecorator struct {
	k BlobKeeper
}

func NewMinGasPFBDecorator(k BlobKeeper) MinGasPFBDecorator {
	return MinGasPFBDecorator{k}
}

// AnteHandle implements the AnteHandler interface. It checks to see
// if the transaction contains a MsgPayForBlobs and if so, checks that
// the transaction has allocated enough gas.
func (d MinGasPFBDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if ctx.IsReCheckTx() {
		return next(ctx, tx, simulate)
	}

	// Skip gas checks during genesis initialization
	if ctx.BlockHeight() == 0 {
		return next(ctx, tx, simulate)
	}

	gasPerByte := appconsts.GasPerBlobByte
	txGas := ctx.GasMeter().GasRemaining()
	err := d.validatePFBHasEnoughGas(tx.GetMsgs(), gasPerByte, txGas)
	if err != nil {
		return ctx, err
	}

	return next(ctx, tx, simulate)
}

// MinGasPFBAdmissionDecorator is a MinGasPFBDecorator for txs that are not in a
// proposed block yet. It does not run in ProcessProposal or FinalizeBlock, so it
// does not change which blocks are valid.
type MinGasPFBAdmissionDecorator struct {
	MinGasPFBDecorator
}

func NewMinGasPFBAdmissionDecorator(k BlobKeeper) MinGasPFBAdmissionDecorator {
	return MinGasPFBAdmissionDecorator{NewMinGasPFBDecorator(k)}
}

// AnteHandle implements the AnteHandler interface.
func (d MinGasPFBAdmissionDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	switch ctx.ExecMode() {
	case sdk.ExecModeCheck, sdk.ExecModeSimulate, sdk.ExecModePrepareProposal:
		return d.MinGasPFBDecorator.AnteHandle(ctx, tx, simulate, next)
	default:
		return next(ctx, tx, simulate)
	}
}

// validatePFBHasEnoughGas iterates through all the msgs and nested msgs to find
// a MsgPayForBlobs. If found, it validates that the txGas is enough to pay for
// the blobs.
func (d MinGasPFBDecorator) validatePFBHasEnoughGas(msgs []sdk.Msg, gasPerByte uint32, txGas uint64) error {
	for _, m := range msgs {
		if execMsg, ok := m.(*authz.MsgExec); ok {
			// Recursively look for PFBs in nested authz messages.
			nestedMsgs, err := execMsg.GetMessages()
			if err != nil {
				return err
			}
			err = d.validatePFBHasEnoughGas(nestedMsgs, gasPerByte, txGas)
			if err != nil {
				return err
			}
		}
		if pfb, ok := m.(*types.MsgPayForBlobs); ok {
			err := validateEnoughGas(pfb, gasPerByte, txGas)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// validateEnoughGas returns an error if the gas needed to pay for the blobs is
// greater than the txGas.
func validateEnoughGas(msg *types.MsgPayForBlobs, gasPerByte uint32, txGas uint64) error {
	gasToConsume := msg.Gas(gasPerByte)
	if gasToConsume > txGas {
		return errors.Wrapf(sdkerrors.ErrInsufficientFee, "not enough gas to pay for blobs (minimum: %d, got: %d)", gasToConsume, txGas)
	}
	return nil
}

type BlobKeeper interface {
	GetParams(ctx sdk.Context) types.Params
}
