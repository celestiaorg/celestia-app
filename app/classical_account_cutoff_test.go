package app_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// TestPreBlockerRecordsClassicalAccountCutoff checks that the first block at
// RejectNewClassicalAccountsVersion records the next account number, and that
// later blocks keep it.
func TestPreBlockerRecordsClassicalAccountCutoff(t *testing.T) {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	ctx := testApp.NewUncachedContext(false, cmtproto.Header{Height: 2, ChainID: testutil.ChainID})
	withVersion := func(ctx sdk.Context, v uint64) sdk.Context {
		params := testApp.GetConsensusParams(ctx)
		params.Version = &cmtproto.VersionParams{App: v}
		return ctx.WithConsensusParams(params)
	}
	preBlock := func(ctx sdk.Context) {
		_, err := testApp.PreBlocker(ctx, &abci.RequestFinalizeBlock{Height: ctx.BlockHeight(), Header: &cmtproto.Header{ChainID: testutil.ChainID, Height: ctx.BlockHeight()}})
		require.NoError(t, err)
	}
	newAccount := func(ctx sdk.Context, addr string) {
		testApp.AccountKeeper.SetAccount(ctx, testApp.AccountKeeper.NewAccountWithAddress(ctx, sdk.AccAddress(addr)))
	}

	preBlock(withVersion(ctx, appconsts.RejectNewClassicalAccountsVersion-1))
	_, found := testApp.MinFeeKeeper.GetClassicalAccountCutoff(ctx)
	require.False(t, found, "no cutoff before the gate")

	newAccount(ctx, "before_gate_________")
	next, err := testApp.AccountKeeper.AccountNumber.Peek(ctx)
	require.NoError(t, err)

	preBlock(withVersion(ctx, appconsts.RejectNewClassicalAccountsVersion))
	got, found := testApp.MinFeeKeeper.GetClassicalAccountCutoff(ctx)
	require.True(t, found)
	require.Equal(t, next, got)

	newAccount(ctx, "after_gate__________")
	preBlock(withVersion(ctx, appconsts.RejectNewClassicalAccountsVersion+1))
	got, found = testApp.MinFeeKeeper.GetClassicalAccountCutoff(ctx)
	require.True(t, found)
	require.Equal(t, next, got, "a later block must not move the cutoff")
}
