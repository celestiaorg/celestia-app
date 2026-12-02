package ante

import (
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
)

var _ sdk.AnteDecorator = TxTimeoutHeightDecorator{}

// TxTimeoutHeightDecorator rejects a tx whose timeout height is lower than the
// height of the earliest block that can include it.
//
// It replaces the SDK decorator of the same name, which compares the timeout
// height with ctx.BlockHeight() in every mode. In CheckTx and ReCheckTx that is
// the height of the last committed block, so the SDK decorator lets a tx into
// the mempool whose timeout height is that height. No later block can include
// such a tx.
type TxTimeoutHeightDecorator struct{}

func NewTxTimeoutHeightDecorator() TxTimeoutHeightDecorator {
	return TxTimeoutHeightDecorator{}
}

func (TxTimeoutHeightDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	timeoutTx, ok := tx.(ante.TxWithTimeoutHeight)
	if !ok {
		return ctx, errorsmod.Wrap(sdkerrors.ErrTxDecode, "expected tx to implement TxWithTimeoutHeight")
	}

	timeoutHeight := timeoutTx.GetTimeoutHeight()
	inclusionHeight := EarliestInclusionHeight(ctx, simulate)
	if timeoutHeight > 0 && uint64(inclusionHeight) > timeoutHeight {
		return ctx, errorsmod.Wrapf(
			sdkerrors.ErrTxTimeoutHeight, "block height: %d, timeout height: %d", inclusionHeight, timeoutHeight,
		)
	}

	return next(ctx, tx, simulate)
}

// EarliestInclusionHeight returns the height of the earliest block that can
// include a tx that is checked with ctx.
//
// In CheckTx and ReCheckTx, ctx has the height of the last committed block, so
// the earliest block is the one after it. In every other mode, ctx has the
// height of the block that the tx is in.
func EarliestInclusionHeight(ctx sdk.Context, simulate bool) int64 {
	// A simulation runs on the CheckTx state, so ctx.IsCheckTx() is true for
	// it too. It keeps the SDK's comparison.
	isMempoolCheck := ctx.IsCheckTx() && !simulate
	if isMempoolCheck {
		return ctx.BlockHeight() + 1
	}
	return ctx.BlockHeight()
}
