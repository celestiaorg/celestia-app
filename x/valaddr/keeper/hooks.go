package keeper

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// Hooks moves a validator's fibre provider record when its consensus key
// rotates. Without it RemoveStaleFibreProviders deletes the record, because no
// validator holds the old consensus address any more.
type Hooks struct {
	// A nil MultiStakingHooks makes every other hook a no-op.
	stakingtypes.MultiStakingHooks
	k Keeper
}

var _ stakingtypes.StakingHooks = Hooks{}

// Hooks returns the staking hooks of the valaddr module.
func (k Keeper) Hooks() Hooks {
	return Hooks{k: k}
}

// AfterValidatorConsKeyUpdated moves the fibre provider record from
// oldConsAddr to newConsAddr, if there is one.
func (h Hooks) AfterValidatorConsKeyUpdated(ctx context.Context, oldConsAddr, newConsAddr sdk.ConsAddress, _ sdk.ValAddress) error {
	info, found := h.k.GetFibreProviderInfo(ctx, oldConsAddr)
	if !found {
		return nil
	}
	if err := h.k.SetFibreProviderInfo(ctx, newConsAddr, info); err != nil {
		return err
	}
	return h.k.DeleteFibreProviderInfo(ctx, oldConsAddr)
}
