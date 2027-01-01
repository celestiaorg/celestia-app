package app

import (
	"context"
	"errors"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

var _ govtypes.GovHooks = voterStakeHooks{}

// minVoterStake is the bonded stake in utia (1 TIA) that an account needs to vote.
var minVoterStake = math.NewInt(1_000_000)

// voterStakeHooks rejects a governance vote from an account with too little
// bonded stake. A hook covers every way to vote: a tx, a MsgExec and an ICA packet.
type voterStakeHooks struct {
	govtypes.MultiGovHooks // no-op for the other hooks
	stakingKeeper          *stakingkeeper.Keeper
}

// AfterProposalVote returns an error, which reverts the vote, if voter has too
// little bonded stake.
func (h voterStakeHooks) AfterProposalVote(ctx context.Context, _ uint64, voter sdk.AccAddress) error {
	enough, err := hasVoterStake(ctx, h.stakingKeeper, voter)
	if err != nil {
		return err
	}
	if !enough {
		return govtypes.ErrInvalidVote.Wrapf("voter %s has less than %sutia of bonded stake", voter, minVoterStake)
	}
	return nil
}

// hasVoterStake returns true if addr operates a bonded validator, which votes
// with the stake of its delegators, or has minVoterStake on bonded validators.
func hasVoterStake(ctx context.Context, stakingKeeper *stakingkeeper.Keeper, addr sdk.AccAddress) (bool, error) {
	validator, err := stakingKeeper.GetValidator(ctx, sdk.ValAddress(addr))
	if err != nil && !errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return false, err
	}
	if err == nil && validator.IsBonded() {
		return true, nil
	}

	stake := math.LegacyZeroDec()
	enough := false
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
		if validator.IsBonded() {
			stake = stake.Add(validator.TokensFromShares(delegation.GetShares()))
		}
		// The conversion from shares can give slightly less than the delegated amount.
		enough = stake.RoundInt().GTE(minVoterStake)
		return enough
	})
	return enough, errors.Join(err, lookupErr)
}
