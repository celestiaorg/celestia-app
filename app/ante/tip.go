package ante

import (
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
)

var _ sdk.AnteDecorator = TipDecorator{}

// TipDecorator rejects a tx with an AuthInfo.tip. No module reads the tip.
type TipDecorator struct{}

// NewTipDecorator returns a new TipDecorator.
func NewTipDecorator() TipDecorator {
	return TipDecorator{}
}

func (TipDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if protoTx, ok := tx.(interface{ GetProtoTx() *txtypes.Tx }); ok {
		if authInfo := protoTx.GetProtoTx().AuthInfo; authInfo != nil && authInfo.Tip != nil { //nolint:staticcheck // the deprecated field still decodes
			return ctx, sdkerrors.ErrNotSupported.Wrap("tx tips are not supported")
		}
	}
	return next(ctx, tx, simulate)
}
