package signal_test

import (
	"testing"

	"cosmossdk.io/core/header"
	"cosmossdk.io/log"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/x/signal/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	tmversion "github.com/cometbft/cometbft/proto/tendermint/version"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// TestAfterValidatorRemovedDeletesSignal checks that the signal of a removed
// validator is deleted, so it can not count again if the same operator creates
// a validator later.
func TestAfterValidatorRemovedDeletesSignal(t *testing.T) {
	keeper, ctx, _ := setup(t)
	valAddr := testutil.ValAddrs[0]

	_, err := keeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: valAddr.String(),
		Version:          2,
	})
	require.NoError(t, err)
	_, err = keeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[1].String(),
		Version:          2,
	})
	require.NoError(t, err)

	require.NoError(t, keeper.Hooks().AfterValidatorRemoved(ctx, sdk.ConsAddress(valAddr), valAddr))

	res, err := keeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 2})
	require.NoError(t, err)
	// Only the signal of ValAddrs[1] (power 1) remains.
	require.EqualValues(t, 1, res.VotingPower)

	// Removing a validator that never signalled is a no-op.
	require.NoError(t, keeper.Hooks().AfterValidatorRemoved(ctx, sdk.ConsAddress(testutil.ValAddrs[2]), testutil.ValAddrs[2]))
}

// TestStakingCallsSignalHooks checks that the app wires the x/signal hooks into
// the staking keeper.
func TestStakingCallsSignalHooks(t *testing.T) {
	cp := app.DefaultConsensusParams()
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(cp)
	ctx := sdk.NewContext(testApp.CommitMultiStore(), tmproto.Header{
		Version: tmversion.Consensus{App: appconsts.Version},
		ChainID: appconsts.TestChainID,
	}, false, log.NewNopLogger()).WithHeaderInfo(header.Info{ChainID: appconsts.TestChainID})

	validators, err := testApp.StakingKeeper.GetAllValidators(ctx)
	require.NoError(t, err)
	valAddr, err := sdk.ValAddressFromBech32(validators[0].OperatorAddress)
	require.NoError(t, err)
	consAddr, err := validators[0].GetConsAddr()
	require.NoError(t, err)

	_, err = testApp.SignalKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: valAddr.String(),
		Version:          appconsts.Version + 1,
	})
	require.NoError(t, err)

	require.NoError(t, testApp.StakingKeeper.Hooks().AfterValidatorRemoved(ctx, consAddr, valAddr))

	res, err := testApp.SignalKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: appconsts.Version + 1})
	require.NoError(t, err)
	require.EqualValues(t, 0, res.VotingPower)
}
