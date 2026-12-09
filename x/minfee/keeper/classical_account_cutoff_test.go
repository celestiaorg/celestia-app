package keeper_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/test/util"
	minfeetypes "github.com/celestiaorg/celestia-app/v12/x/minfee/types"
	"github.com/stretchr/testify/require"
)

func TestClassicalAccountCutoff(t *testing.T) {
	testApp, _ := util.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	ctx := testApp.GetBaseApp().NewContext(true)
	k := testApp.MinFeeKeeper

	_, found := k.GetClassicalAccountCutoff(ctx)
	require.False(t, found)

	k.SetClassicalAccountCutoff(ctx, 0)
	got, found := k.GetClassicalAccountCutoff(ctx)
	require.True(t, found)
	require.Zero(t, got)

	k.SetClassicalAccountCutoff(ctx, 1<<40+7)
	got, found = k.GetClassicalAccountCutoff(ctx)
	require.True(t, found)
	require.Equal(t, uint64(1<<40+7), got)

	// The cutoff does not disturb the params.
	require.Equal(t, minfeetypes.DefaultParams(), k.GetParams(ctx))

	// A value of the wrong length reads as not recorded.
	ctx.KVStore(testApp.GetKey(minfeetypes.StoreKey)).Set([]byte(minfeetypes.ClassicalAccountCutoffKey), []byte{1, 2, 3})
	_, found = k.GetClassicalAccountCutoff(ctx)
	require.False(t, found)
}
