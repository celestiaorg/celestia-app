package ante

import (
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// SimulateGasLimitDecorator limits a simulation to MaxSDKGas gas. A tx whose
// only message is MsgPayForBlobs is exempt, because its gas grows with its blobs.
type SimulateGasLimitDecorator struct{}

// NewSimulateGasLimitDecorator returns a new SimulateGasLimitDecorator. It must run
// after SetUpContextDecorator and before any gas is consumed.
func NewSimulateGasLimitDecorator() SimulateGasLimitDecorator {
	return SimulateGasLimitDecorator{}
}

func (SimulateGasLimitDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if simulate && !paysOnlyForBlobs(tx) {
		ctx = ctx.WithGasMeter(storetypes.NewGasMeter(appconsts.MaxSDKGas))
	}
	return next(ctx, tx, simulate)
}

// paysOnlyForBlobs reports whether tx has one message, a MsgPayForBlobs.
func paysOnlyForBlobs(tx sdk.Tx) bool {
	msgs := tx.GetMsgs()
	if len(msgs) != 1 {
		return false
	}
	_, ok := msgs[0].(*blobtypes.MsgPayForBlobs)
	return ok
}
