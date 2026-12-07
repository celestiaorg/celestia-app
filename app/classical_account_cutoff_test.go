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

// TestProposalHandlersRecordClassicalAccountCutoff checks that PrepareProposal
// and ProcessProposal record the cutoff on their branch before any tx runs,
// so a tx on the first block at the gate version sees the cutoff that
// PreBlocker records in FinalizeBlock.
func TestProposalHandlersRecordClassicalAccountCutoff(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appVersion uint64
		want       bool
	}{
		{"before gate", appconsts.RejectNewClassicalAccountsVersion - 1, false},
		{"at gate", appconsts.RejectNewClassicalAccountsVersion, true},
	} {
		for _, handler := range []string{"prepare", "process"} {
			t.Run(tc.name+"/"+handler, func(t *testing.T) {
				testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
				header := cmtproto.Header{Height: 2, ChainID: testutil.ChainID}
				ctx := testApp.NewUncachedContext(false, header)
				params := testApp.GetConsensusParams(ctx)
				params.Version = &cmtproto.VersionParams{App: tc.appVersion}
				ctx = ctx.WithConsensusParams(params)
				next, err := testApp.AccountKeeper.AccountNumber.Peek(ctx)
				require.NoError(t, err)

				switch handler {
				case "prepare":
					_, err = testApp.PrepareProposalHandler(ctx, &abci.RequestPrepareProposal{Height: 2, MaxTxBytes: 1 << 20})
					require.NoError(t, err)
				case "process":
					// The empty block may be rejected for its data root; the
					// cutoff is recorded before that check.
					_, err = testApp.ProcessProposalHandler(ctx, &abci.RequestProcessProposal{Height: 2})
					require.NoError(t, err)
				}

				got, found := testApp.MinFeeKeeper.GetClassicalAccountCutoff(ctx)
				require.Equal(t, tc.want, found)
				if tc.want {
					require.Equal(t, next, got)
				}
			})
		}
	}
}

// TestPrepareCheckStaterRecordsClassicalAccountCutoff checks that the check
// state after the commit that sets the gate version already has the cutoff,
// so CheckTx does not treat accounts it creates as existing.
func TestPrepareCheckStaterRecordsClassicalAccountCutoff(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appVersion uint64
		want       bool
	}{
		{"before gate", appconsts.RejectNewClassicalAccountsVersion - 1, false},
		{"at gate", appconsts.RejectNewClassicalAccountsVersion, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
			ctx := testApp.NewUncachedContext(true, cmtproto.Header{Height: 2, ChainID: testutil.ChainID})
			require.NoError(t, testApp.SetAppVersion(ctx, tc.appVersion))
			next, err := testApp.AccountKeeper.AccountNumber.Peek(ctx)
			require.NoError(t, err)

			testApp.PrepareCheckStater(ctx)

			got, found := testApp.MinFeeKeeper.GetClassicalAccountCutoff(ctx)
			require.Equal(t, tc.want, found)
			if tc.want {
				require.Equal(t, next, got)
			}
		})
	}
}
