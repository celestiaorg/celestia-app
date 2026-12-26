package app

import (
	"context"

	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v11/app/errors"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

type simulateFn = func(txBytes []byte) (sdk.GasInfo, *sdk.Result, error)

// checkSimulateTxSize returns an error if txBytes is larger than MaxTxSize,
// the limit that CheckTx applies. Simulate has no size limit of its own, and
// some messages hold data whose decoding cost grows faster than its size.
func checkSimulateTxSize(txBytes []byte) error {
	if len(txBytes) > appconsts.MaxTxSize {
		return errors.Wrapf(apperr.ErrTxExceedsMaxSize, "tx size %d bytes is larger than the application's configured MaxTxSize of %d bytes", len(txBytes), appconsts.MaxTxSize)
	}
	return nil
}

// simulateWithMaxTxSize wraps a simulate function and rejects a tx larger
// than MaxTxSize before it runs.
func simulateWithMaxTxSize(next simulateFn) simulateFn {
	return func(txBytes []byte) (sdk.GasInfo, *sdk.Result, error) {
		if err := checkSimulateTxSize(txBytes); err != nil {
			return sdk.GasInfo{}, nil, err
		}
		return next(txBytes)
	}
}

// isSimulateQueryPath reports whether BaseApp.Query sends path to Simulate.
func isSimulateQueryPath(path string) bool {
	parts := baseapp.SplitABCIQueryPath(path)
	if len(parts) < 2 {
		return false
	}
	return parts[0] == baseapp.QueryPathApp && parts[1] == "simulate"
}

// Query rejects an /app/simulate query whose tx is larger than MaxTxSize and a
// gRPC query whose request is nested too deeply, and passes every other query
// to BaseApp.Query.
func (app *App) Query(ctx context.Context, req *abci.RequestQuery) (*abci.ResponseQuery, error) {
	if isSimulateQueryPath(req.Path) {
		if err := checkSimulateTxSize(req.Data); err != nil {
			return sdkerrors.QueryResult(err, false), nil
		}
		if err := checkTxDepth(app.encodingConfig.InterfaceRegistry, req.Data); err != nil {
			return sdkerrors.QueryResult(err, false), nil
		}
	}
	// Only a path that the router serves names a method, so look up no other path.
	if app.GRPCQueryRouter().Route(req.Path) != nil {
		if md := requestDescriptor(app.encodingConfig.InterfaceRegistry, req.Path); md != nil {
			if err := checkRequestDepth(app.encodingConfig.InterfaceRegistry, req.Data, md); err != nil {
				return sdkerrors.QueryResult(err, false), nil
			}
		}
	}
	return app.BaseApp.Query(ctx, req)
}
