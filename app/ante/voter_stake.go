package ante

import (
	"context"
	"errors"

	"cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

var _ sdk.AnteDecorator = VoterStakeDecorator{}

// minVoterStake is the bonded stake in utia (1 TIA) that an account needs to vote.
var minVoterStake = math.NewInt(1_000_000)

// StakingKeeper reads validators and delegations.
type StakingKeeper interface {
	GetValidator(ctx context.Context, addr sdk.ValAddress) (stakingtypes.Validator, error)
	IterateDelegations(ctx context.Context, delegator sdk.AccAddress, fn func(index int64, delegation stakingtypes.DelegationI) (stop bool)) error
}

// VoterStakeDecorator rejects a governance vote from an account with too little
// bonded stake in CheckTx, recheck, simulation and PrepareProposal. It does not
// change block validity.
type VoterStakeDecorator struct {
	stakingKeeper StakingKeeper
}

// NewVoterStakeDecorator returns a new VoterStakeDecorator.
func NewVoterStakeDecorator(stakingKeeper StakingKeeper) VoterStakeDecorator {
	return VoterStakeDecorator{stakingKeeper: stakingKeeper}
}

func (d VoterStakeDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	switch ctx.ExecMode() {
	case sdk.ExecModeCheck, sdk.ExecModeReCheck, sdk.ExecModeSimulate, sdk.ExecModePrepareProposal:
	default:
		return next(ctx, tx, simulate)
	}
	for _, msg := range tx.GetMsgs() {
		if err := d.checkMsg(ctx, msg); err != nil {
			return ctx, err
		}
		exec, ok := msg.(*authz.MsgExec)
		if !ok {
			continue
		}
		// NestedMsgDecorator rejects deeper nesting.
		nested, err := exec.GetMessages()
		if err != nil {
			return ctx, err
		}
		for _, nestedMsg := range nested {
			if err := d.checkMsg(ctx, nestedMsg); err != nil {
				return ctx, err
			}
		}
	}
	return next(ctx, tx, simulate)
}

func (d VoterStakeDecorator) checkMsg(ctx sdk.Context, msg sdk.Msg) error {
	var voter string
	switch msg := msg.(type) {
	case *govv1.MsgVote:
		voter = msg.Voter
	case *govv1.MsgVoteWeighted:
		voter = msg.Voter
	case *govv1beta1.MsgVote:
		voter = msg.Voter
	case *govv1beta1.MsgVoteWeighted:
		voter = msg.Voter
	default:
		return nil
	}
	voterAddr, err := sdk.AccAddressFromBech32(voter)
	if err != nil {
		return err
	}
	enough, err := d.hasVoterStake(ctx, voterAddr)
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
func (d VoterStakeDecorator) hasVoterStake(ctx context.Context, addr sdk.AccAddress) (bool, error) {
	validator, err := d.stakingKeeper.GetValidator(ctx, sdk.ValAddress(addr))
	if err != nil && !errors.Is(err, stakingtypes.ErrNoValidatorFound) {
		return false, err
	}
	if err == nil && validator.IsBonded() {
		return true, nil
	}

	stake := math.LegacyZeroDec()
	enough := false
	var lookupErr error
	err = d.stakingKeeper.IterateDelegations(ctx, addr, func(_ int64, delegation stakingtypes.DelegationI) bool {
		valAddr, err := sdk.ValAddressFromBech32(delegation.GetValidatorAddr())
		if err != nil {
			lookupErr = err
			return true
		}
		validator, err := d.stakingKeeper.GetValidator(ctx, valAddr)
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
