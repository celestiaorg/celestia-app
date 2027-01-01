package app_test

import (
	"testing"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/app"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestVoteRequiresBondedStake checks that only accounts with at least 1 TIA on
// bonded validators, and bonded validators, can vote on a proposal.
func TestVoteRequiresBondedStake(t *testing.T) {
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	account := testfactory.GetAddress(kr, accounts[0])
	baseCtx := testApp.NewUncachedContext(false, cmtproto.Header{Time: testutil.GenesisTime, ChainID: testutil.ChainID})

	proposal, err := testApp.GovKeeper.SubmitProposal(baseCtx, nil, "", "title", "summary", account, false)
	require.NoError(t, err)
	require.NoError(t, testApp.GovKeeper.ActivateVotingPeriod(baseCtx, proposal))

	validators, err := testApp.StakingKeeper.GetBondedValidatorsByPower(baseCtx)
	require.NoError(t, err)
	validator := validators[0]
	valAddr, err := sdk.ValAddressFromBech32(validator.GetOperator())
	require.NoError(t, err)
	delegate := func(ctx sdk.Context, amount int64) {
		_, err := testApp.StakingKeeper.Delegate(ctx, account, math.NewInt(amount), stakingtypes.Unbonded, validator, true)
		require.NoError(t, err)
	}

	delegateToSecondValidator := func(ctx sdk.Context, amount int64) {
		operator := sdk.ValAddress(ed25519.GenPrivKey().PubKey().Address())
		second, err := stakingtypes.NewValidator(operator.String(), ed25519.GenPrivKey().PubKey(), stakingtypes.Description{})
		require.NoError(t, err)
		second.Status = stakingtypes.Bonded
		require.NoError(t, testApp.StakingKeeper.SetValidator(ctx, second))
		require.NoError(t, testApp.StakingKeeper.Hooks().AfterValidatorCreated(ctx, operator))
		_, err = testApp.StakingKeeper.Delegate(ctx, account, math.NewInt(amount), stakingtypes.Unbonded, second, true)
		require.NoError(t, err)
	}

	for _, tc := range []struct {
		name  string
		voter sdk.AccAddress
		setup func(ctx sdk.Context)
		valid bool
	}{
		{name: "no delegation", voter: account, setup: func(sdk.Context) {}},
		{name: "delegation to a validator that is not bonded", voter: account, setup: func(ctx sdk.Context) {
			delegate(ctx, 1_000_000)
			val, err := testApp.StakingKeeper.GetValidator(ctx, valAddr)
			require.NoError(t, err)
			val.Status = stakingtypes.Unbonding
			require.NoError(t, testApp.StakingKeeper.SetValidator(ctx, val))
		}},
		{name: "delegation to a bonded validator", voter: account, setup: func(ctx sdk.Context) {
			delegate(ctx, 1_000_000)
		}, valid: true},
		{name: "delegation below the minimum", voter: account, setup: func(ctx sdk.Context) {
			delegate(ctx, 999_999)
		}},
		{name: "delegations that reach the minimum together", voter: account, setup: func(ctx sdk.Context) {
			delegate(ctx, 500_000)
			delegateToSecondValidator(ctx, 500_000)
		}, valid: true},
		{name: "delegations that are below the minimum together", voter: account, setup: func(ctx sdk.Context) {
			delegate(ctx, 500_000)
			delegateToSecondValidator(ctx, 499_999)
		}},
		{name: "minimum delegation to a validator that was slashed before", voter: account, setup: func(ctx sdk.Context) {
			val, err := testApp.StakingKeeper.GetValidator(ctx, valAddr)
			require.NoError(t, err)
			val.Tokens = val.Tokens.MulRaw(98).QuoRaw(100).SubRaw(1)
			require.NoError(t, testApp.StakingKeeper.SetValidator(ctx, val))
			_, err = testApp.StakingKeeper.Delegate(ctx, account, math.NewInt(1_000_000), stakingtypes.Unbonded, val, true)
			require.NoError(t, err)
		}, valid: true},
		{name: "bonded validator without a self-delegation", voter: sdk.AccAddress(valAddr), setup: func(ctx sdk.Context) {
			delegations, err := testApp.StakingKeeper.GetDelegatorDelegations(ctx, sdk.AccAddress(valAddr), 1)
			require.NoError(t, err)
			require.Empty(t, delegations)
		}, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vote := govv1.NewMsgVote(tc.voter, proposal.Id, govv1.OptionYes, "")
			exec := authz.NewMsgExec(tc.voter, []sdk.Msg{vote})
			for _, msg := range []sdk.Msg{
				vote,
				govv1.NewMsgVoteWeighted(tc.voter, proposal.Id, govv1.NewNonSplitVoteOption(govv1.OptionYes), ""),
				govv1beta1.NewMsgVote(tc.voter, proposal.Id, govv1beta1.OptionYes),
				govv1beta1.NewMsgVoteWeighted(tc.voter, proposal.Id, govv1beta1.NewNonSplitVoteOption(govv1beta1.OptionYes)),
				&exec,
			} {
				ctx, _ := baseCtx.CacheContext()
				tc.setup(ctx)
				_, err := testApp.MsgServiceRouter().Handler(msg)(ctx, msg)
				if !tc.valid {
					require.ErrorIs(t, err, govtypes.ErrInvalidVote, sdk.MsgTypeURL(msg))
					continue
				}
				require.NoError(t, err, sdk.MsgTypeURL(msg))
				voted, err := testApp.GovKeeper.Votes.Has(ctx, collections.Join(proposal.Id, tc.voter))
				require.NoError(t, err)
				require.True(t, voted)
			}
		})
	}
}
