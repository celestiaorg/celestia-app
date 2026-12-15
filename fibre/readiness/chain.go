package readiness

import (
	"context"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre/state"
	"github.com/celestiaorg/celestia-app/v13/fibre/validator"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	core "github.com/cometbft/cometbft/types"
)

const benchChainID = "fibre-readiness"

// benchChain stands in for the app node: a fixed validator set and every
// payment promise accepted.
type benchChain struct {
	set validator.Set
}

func (c benchChain) Head(context.Context) (validator.Set, error) { return c.set, nil }

func (c benchChain) GetByHeight(_ context.Context, height uint64) (validator.Set, error) {
	return validator.Set{ValidatorSet: c.set.ValidatorSet, Height: height}, nil
}

func (benchChain) GetHost(context.Context, *core.Validator) (validator.Host, error) { return "", nil }

func (benchChain) ChainID() string { return benchChainID }

func (c benchChain) VerifyPromise(context.Context, *state.PaymentPromise) (state.VerifiedPromise, error) {
	return state.VerifiedPromise{ShardRetention: fibretypes.DefaultShardRetention}, nil
}

func (benchChain) FullStakeStorageBudget(context.Context) (int64, error) { return 0, nil }

func (c benchChain) NodeStatus(context.Context) (state.NodeStatus, error) {
	return state.NodeStatus{ChainID: benchChainID, Height: c.set.Height, BlockTime: time.Now()}, nil
}

func (benchChain) ProviderRegistration(context.Context, core.Address) (state.ProviderRegistration, error) {
	return state.ProviderRegistration{Found: true}, nil
}

func (benchChain) Start(context.Context) error { return nil }
func (benchChain) Stop(context.Context) error  { return nil }
