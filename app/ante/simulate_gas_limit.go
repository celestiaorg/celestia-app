package ante

import (
	storetypes "cosmossdk.io/store/types"
	blobtypes "github.com/celestiaorg/celestia-app/v11/x/blob/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// maxSimulateGas is the maximum gas that a simulation can use. It is a limit of
// this node's query service only: it does not limit the gas of a tx in a block.
const maxSimulateGas = 100_000_000

// SimulateGasLimitDecorator limits a simulation to maxSimulateGas gas. A tx whose
// only message is MsgPayForBlobs is exempt, because its gas grows with its blobs.
type SimulateGasLimitDecorator struct{}

// NewSimulateGasLimitDecorator returns a new SimulateGasLimitDecorator. It must run
// after SetUpContextDecorator and before any gas is consumed.
func NewSimulateGasLimitDecorator() SimulateGasLimitDecorator {
	return SimulateGasLimitDecorator{}
}

func (SimulateGasLimitDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if simulate && !paysOnlyForBlobs(tx) {
		ctx = ctx.WithGasMeter(storetypes.NewGasMeter(maxSimulateGas))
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
