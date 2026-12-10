package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/core/appmodule"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/ante"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	coretypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

func TestConsensusParamFilterBlockMaxBytesFloor(t *testing.T) {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	filter := testApp.GovParamFilters()[sdk.MsgTypeURL((*consensustypes.MsgUpdateParams)(nil))]

	stakingParams, err := testApp.StakingKeeper.GetParams(testApp.NewContext(true))
	require.NoError(t, err)
	evidence := app.EvidenceParams()
	floor := int64(1<<30) - coretypes.MaxDataBytes(1<<30, evidence.MaxBytes, int(stakingParams.MaxValidators))

	msg := func(maxBytes int64) *consensustypes.MsgUpdateParams {
		return &consensustypes.MsgUpdateParams{
			Authority: "authority",
			Block:     &cmtproto.BlockParams{MaxBytes: maxBytes, MaxGas: -1},
			Evidence:  evidence,
			Validator: &cmtproto.ValidatorParams{PubKeyTypes: []string{coretypes.ABCIPubKeyTypeEd25519}},
			Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
		}
	}
	ctx := testApp.NewContext(true)

	require.NoError(t, filter(ctx, msg(floor)))
	require.ErrorIs(t, filter(ctx, msg(floor-1)), sdkerrors.ErrUnauthorized)
}

// TestProposalExecutionChecksBlockMaxBytesFloor checks the floor when a
// proposal executes. The proposal raises max_validators and lowers
// block.max_bytes; at submission each message is checked against the state
// then, so a floor for the old max_validators passes there.
func TestProposalExecutionChecksBlockMaxBytesFloor(t *testing.T) {
	for _, tt := range []struct {
		name          string
		floorForExtra uint32 // validators above the current max_validators
		wantPassed    bool
	}{
		{"floor for the old max_validators", 0, false},
		{"floor for the new max_validators", 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
			ctx := a.NewUncachedContext(false, cmtproto.Header{Time: testutil.GenesisTime})
			govAddr := authtypes.NewModuleAddress(govtypes.ModuleName)
			staking, err := a.StakingKeeper.GetParams(ctx)
			require.NoError(t, err)
			staking.UnbondingTime = appconsts.UnbondingTime
			require.NoError(t, a.StakingKeeper.SetParams(ctx, staking))
			consensus, err := a.ConsensusKeeper.ParamsStore.Get(ctx)
			require.NoError(t, err)
			ctx = ctx.WithConsensusParams(consensus)

			raised := staking
			raised.MaxValidators++
			vals := int(staking.MaxValidators + tt.floorForExtra)
			floor := int64(1<<30) - coretypes.MaxDataBytes(1<<30, consensus.Evidence.MaxBytes, vals)
			msgs := []sdk.Msg{
				&stakingtypes.MsgUpdateParams{Authority: govAddr.String(), Params: raised},
				&consensustypes.MsgUpdateParams{
					Authority: govAddr.String(),
					Block:     &cmtproto.BlockParams{MaxBytes: floor, MaxGas: consensus.Block.MaxGas},
					Evidence:  consensus.Evidence,
					Validator: consensus.Validator,
					Abci:      consensus.Abci,
				},
			}
			require.NoError(t, ante.NewParamFilterDecorator(a.GovParamFilters()).ValidateMsgs(ctx, msgs))

			proposal, err := a.GovKeeper.SubmitProposal(ctx, msgs, "", "title", "summary", govAddr, false)
			require.NoError(t, err)
			require.NoError(t, a.GovKeeper.ActivateVotingPeriod(ctx, proposal))
			validators, err := a.StakingKeeper.GetAllValidators(ctx)
			require.NoError(t, err)
			for _, val := range validators {
				addr, err := sdk.ValAddressFromBech32(val.OperatorAddress)
				require.NoError(t, err)
				require.NoError(t, a.GovKeeper.AddVote(ctx, proposal.Id, sdk.AccAddress(addr), govv1.NewNonSplitVoteOption(govv1.OptionYes), ""))
			}
			govParams, err := a.GovKeeper.Params.Get(ctx)
			require.NoError(t, err)
			ctx = ctx.WithBlockTime(testutil.GenesisTime.Add(*govParams.VotingPeriod + time.Second))
			require.NoError(t, a.ModuleManager.Modules[govtypes.ModuleName].(appmodule.HasEndBlocker).EndBlock(ctx))

			got, err := a.GovKeeper.Proposals.Get(ctx, proposal.Id)
			require.NoError(t, err)
			gotStaking, err := a.StakingKeeper.GetParams(ctx)
			require.NoError(t, err)
			gotConsensus, err := a.ConsensusKeeper.ParamsStore.Get(ctx)
			require.NoError(t, err)
			if !tt.wantPassed {
				require.Equal(t, govv1.StatusFailed, got.Status)
				require.Equal(t, staking, gotStaking)
				require.Equal(t, consensus.Block.MaxBytes, gotConsensus.Block.MaxBytes)
				return
			}
			require.Equal(t, govv1.StatusPassed, got.Status, got.FailedReason)
			require.Equal(t, raised.MaxValidators, gotStaking.MaxValidators)
			require.Equal(t, floor, gotConsensus.Block.MaxBytes)
		})
	}
}
