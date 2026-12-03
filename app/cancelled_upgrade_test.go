package app_test

import (
	"os"
	"path/filepath"
	"testing"

	"cosmossdk.io/core/header"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/test/util"
	signaltypes "github.com/celestiaorg/celestia-app/v11/x/signal/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// TestCancelledCortoV12Upgrade checks that the cancelled Corto v12 upgrade is
// dropped at its height while any other upgrade still applies.
func TestCancelledCortoV12Upgrade(t *testing.T) {
	const cancelledHeight = 2_766_606
	testCases := []struct {
		name          string
		chainID       string
		upgradeHeight int64
		wantVersion   uint64
	}{
		{"corto cancelled height", appconsts.CortoChainID, cancelledHeight, appconsts.Version},
		{"corto other height", appconsts.CortoChainID, cancelledHeight + 1, 12},
		{"mocha same height", appconsts.MochaChainID, cancelledHeight, 12},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			originalHome := app.NodeHome
			app.NodeHome = t.TempDir()
			t.Cleanup(func() { app.NodeHome = originalHome })

			testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
			tryHeight := tc.upgradeHeight - appconsts.GetUpgradeHeightDelay(tc.chainID)
			ctx := testApp.NewContext(false).
				WithChainID(tc.chainID).
				WithBlockHeader(cmtproto.Header{ChainID: tc.chainID, Height: tryHeight, Version: cmtversion.Consensus{App: appconsts.Version}}).
				WithHeaderInfo(header.Info{ChainID: tc.chainID, Height: tryHeight})

			vals, err := testApp.StakingKeeper.GetAllValidators(ctx)
			require.NoError(t, err)
			for _, val := range vals {
				_, err := testApp.SignalKeeper.SignalVersion(ctx, signaltypes.NewMsgSignalVersion(val.OperatorAddress, 12))
				require.NoError(t, err)
			}
			_, err = testApp.SignalKeeper.TryUpgrade(ctx, signaltypes.NewMsgTryUpgrade(sdk.AccAddress(vals[0].GetOperator())))
			require.NoError(t, err)
			upgrade, err := testApp.SignalKeeper.GetUpgrade(ctx, nil)
			require.NoError(t, err)
			require.Equal(t, &signaltypes.Upgrade{AppVersion: 12, UpgradeHeight: tc.upgradeHeight}, upgrade.Upgrade)

			ctx = ctx.WithBlockHeight(tc.upgradeHeight).
				WithBlockHeader(cmtproto.Header{ChainID: tc.chainID, Height: tc.upgradeHeight, Version: cmtversion.Consensus{App: appconsts.Version}}).
				WithHeaderInfo(header.Info{ChainID: tc.chainID, Height: tc.upgradeHeight})
			_, err = testApp.EndBlocker(ctx)
			require.NoError(t, err)

			version, err := testApp.AppVersion(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.wantVersion, version)
			require.False(t, testApp.SignalKeeper.IsUpgradePending(ctx))
			_, err = os.Stat(filepath.Join(app.NodeHome, "data", upgradetypes.UpgradeInfoFilename))
			if tc.wantVersion == appconsts.Version {
				require.ErrorIs(t, err, os.ErrNotExist)
				tally, err := testApp.SignalKeeper.VersionTally(ctx, &signaltypes.QueryVersionTallyRequest{Version: 12})
				require.NoError(t, err)
				require.Zero(t, tally.VotingPower)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
