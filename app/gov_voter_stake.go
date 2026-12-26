package app

import (
	"context"
	"errors"

	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

var _ govtypes.GovHooks = voterStakeHooks{}

// voterStakeHooks rejects a governance vote from an account without bonded
// stake. Such a vote adds no voting power. A hook covers every way to vote: a tx, a MsgExec and an ICA packet.
type voterStakeHooks struct {
	govtypes.MultiGovHooks // no-op for the other hooks
	stakingKeeper          *stakingkeeper.Keeper
}

// AfterProposalVote returns an error, which reverts the vote, if voter has no
// bonded stake.
func (h voterStakeHooks) AfterProposalVote(ctx context.Context, _ uint64, voter sdk.AccAddress) error {
	bonded, err := hasBondedStake(ctx, h.stakingKeeper, voter)
	if err != nil {
		return err
	}
	if !bonded {
		return govtypes.ErrInvalidVote.Wrapf("voter %s has no bonded stake", voter)
	}
	return nil
}

// hasBondedStake returns true if addr operates a bonded validator, which votes
// with the stake of its delegators, or has tokens delegated to one.
func hasBondedStake(ctx context.Context, stakingKeeper *stakingkeeper.Keeper, addr sdk.AccAddress) (bool, error) {
	validator, err := stakingKeeper.GetValidator(ctx, sdk.ValAddress(addr))
	if err != nil && !errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return false, err
	}
	if err == nil && validator.IsBonded() {
		return true, nil
	}

	var bonded bool
	var lookupErr error
	err = stakingKeeper.IterateDelegations(ctx, addr, func(_ int64, delegation stakingtypes.DelegationI) bool {
		valAddr, err := sdk.ValAddressFromBech32(delegation.GetValidatorAddr())
		if err != nil {
			lookupErr = err
			return true
		}
		validator, err := stakingKeeper.GetValidator(ctx, valAddr)
		if err != nil {
			lookupErr = err
			return true
		}
		bonded = validator.IsBonded() && validator.TokensFromShares(delegation.GetShares()).TruncateInt().IsPositive()
		return bonded
	})
	return bonded, errors.Join(err, lookupErr)
}
