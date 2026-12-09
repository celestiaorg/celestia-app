package ante

import (
	"cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/x/blob/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

// MinGasPFBDecorator helps to prevent a PFB from being included in a block
// but running out of gas in DeliverTx (effectively getting DA for free)
// This decorator should be run after any decorator that consumes gas.
type MinGasPFBDecorator struct{}

func NewMinGasPFBDecorator() MinGasPFBDecorator {
	return MinGasPFBDecorator{}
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

// MaxBlobGas returns the largest gas that any MsgPayForBlobs in msgs needs to
// pay for its blobs. That is the gas MinGasPFBDecorator requires to be left
// when it runs. Like the decorator, it also looks inside authz MsgExec. It
// returns 0 if msgs has no MsgPayForBlobs.
func MaxBlobGas(msgs []sdk.Msg) (uint64, error) {
	var maxBlobGas uint64
	for _, m := range msgs {
		if execMsg, ok := m.(*authz.MsgExec); ok {
			nestedMsgs, err := execMsg.GetMessages()
			if err != nil {
				return 0, err
			}
			nestedBlobGas, err := MaxBlobGas(nestedMsgs)
			if err != nil {
				return 0, err
			}
			maxBlobGas = max(maxBlobGas, nestedBlobGas)
		}
		if pfb, ok := m.(*types.MsgPayForBlobs); ok {
			if err := types.ValidateShareVersionsCoverBlobSizes(pfb); err != nil {
				return 0, err
			}
			maxBlobGas = max(maxBlobGas, pfb.Gas(appconsts.GasPerBlobByte))
		}
	}
	return maxBlobGas, nil
}

// validateEnoughGas returns an error if the gas needed to pay for the blobs is
// greater than the txGas.
func validateEnoughGas(msg *types.MsgPayForBlobs, gasPerByte uint32, txGas uint64) error {
	if err := types.ValidateShareVersionsCoverBlobSizes(msg); err != nil {
		return err
	}
	gasToConsume := msg.Gas(gasPerByte)
	if gasToConsume > txGas {
		return errors.Wrapf(sdkerrors.ErrInsufficientFee, "not enough gas to pay for blobs (minimum: %d, got: %d)", gasToConsume, txGas)
	}
	return nil
}

type BlobKeeper interface {
	GetParams(ctx sdk.Context) types.Params
}
