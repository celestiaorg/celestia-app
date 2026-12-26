package ante

import (
	storetypes "cosmossdk.io/store/types"
	blobtypes "github.com/celestiaorg/celestia-app/v11/x/blob/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// maxSimulateGas is the maximum gas that a simulation can use. It is a limit of
// this node's query service only: it does not limit the gas of a tx in a block.
const maxSimulateGas = 100_000_000

// SimulateGasLimitDecorator limits a simulation to maxSimulateGas gas, except for a tx
// whose only message is MsgPayForBlobs. Such a tx pays for the size of its blobs,
// which can need more gas, and its work is proportional to its size.
// SetUpContextDecorator gives a simulation an infinite gas meter, because the
// sender does not know the gas limit of the tx yet.
//
// Contract: must be called after SetUpContextDecorator and before any gas is
// consumed.
type SimulateGasLimitDecorator struct{}

// NewSimulateGasLimitDecorator returns a new SimulateGasLimitDecorator.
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
