package app

import (
	"cosmossdk.io/errors"
	apperr "github.com/celestiaorg/celestia-app/v12/app/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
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

// oversizedSimulateQueryResponse returns an error response for an
// /app/simulate query whose tx is larger than MaxTxSize, and nil otherwise.
func oversizedSimulateQueryResponse(req *abci.RequestQuery) *abci.ResponseQuery {
	if !isSimulateQueryPath(req.Path) {
		return nil
	}
	if err := checkSimulateTxSize(req.Data); err != nil {
		return sdkerrors.QueryResult(err, false)
	}
	return nil
}
