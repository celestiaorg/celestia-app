package ante

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

var _ sdk.AnteDecorator = TipDecorator{}

// TipDecorator rejects a tx with an AuthInfo.tip in CheckTx, recheck, simulation
// and PrepareProposal. No module reads the tip. It is mempool and proposal policy
// only, not a block validity rule.
type TipDecorator struct{}

// NewTipDecorator returns a new TipDecorator.
func NewTipDecorator() TipDecorator {
	return TipDecorator{}
}

func (TipDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	switch ctx.ExecMode() {
	case sdk.ExecModeCheck, sdk.ExecModeReCheck, sdk.ExecModeSimulate, sdk.ExecModePrepareProposal:
	default:
		return next(ctx, tx, simulate)
	}
	if protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx }); ok {
		if authInfo := protoTx.GetProtoTx().AuthInfo; authInfo != nil && authInfo.Tip != nil { //nolint:staticcheck // the deprecated field still decodes
			return ctx, sdkerrors.ErrNotSupported.Wrap("tx tips are not supported")
		}
	}
	return next(ctx, tx, simulate)
}
