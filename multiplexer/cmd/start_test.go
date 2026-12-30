package cmd

import (
	"path/filepath"
	"testing"

	"cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/abci"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/appd"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	db "github.com/cosmos/cosmos-db"
	"github.com/stretchr/testify/require"
)

func TestBinariesToKeep(t *testing.T) {
	binary := func(tag string) *appd.Appd {
		a, err := appd.New(tag, []byte("compressed"))
		require.NoError(t, err)
		return a
	}
	v3, v4, v10, v11 := binary("v3.13.0"), binary("v4.1.0"), binary("v10.6.0"), binary("v11.0.0")
	versions := abci.Versions{
		newVersion(1, v3), newVersion(2, v3), newVersion(3, v3),
		newVersion(4, v4), newVersion(10, v10), newVersion(11, v11),
		newVersion(12, nil), // the native app has no extracted binary
	}

	tests := []struct {
		name       string
		appVersion uint64
		want       []string
	}{
		{"no state keeps every binary", 0, []string{"v3.13.0", "v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"genesis app version keeps every binary", 1, []string{"v3.13.0", "v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"a binary shared with a current version is kept", 2, []string{"v3.13.0", "v3.13.0", "v4.1.0", "v10.6.0", "v11.0.0"}},
		{"older binaries are dropped", 10, []string{"v10.6.0", "v11.0.0"}},
		{"only the current binary at its version", 11, []string{"v11.0.0"}},
		{"the native app keeps no binary", 12, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.ElementsMatch(t, tc.want, binariesToKeep(versions, tc.appVersion))
		})
	}
}

func TestPreviousAppVersion(t *testing.T) {
	binary := func(tag string) *appd.Appd {
		a, err := appd.New(tag, []byte("compressed"))
		require.NoError(t, err)
		return a
	}
	v3, v4 := binary("v3.13.0"), binary("v4.1.0")
	versions := abci.Versions{newVersion(2, v3), newVersion(3, v3), newVersion(4, v4)}

	tests := []struct {
		name       string
		last, next uint64 // app versions of the last and the next block
		appHeight  int64
		want       uint64 // 0 means no previous app
	}{
		{name: "next app has not committed", last: 3, next: 4, appHeight: 10, want: 3},
		{name: "next app has committed", last: 3, next: 4, appHeight: 11},
		{name: "no switch", last: 4, next: 4, appHeight: 10},
		{name: "same binary", last: 2, next: 3, appHeight: 10},
		{name: "next app is native", last: 4, next: 5, appHeight: 10, want: 4},
		{name: "native app has committed", last: 4, next: 5, appHeight: 11},
		{name: "native app on both sides", last: 5, next: 5, appHeight: 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cmtcfg.DefaultConfig()
			cfg.SetRoot(t.TempDir())
			cfg.DBPath = "cometdb" // the app does not follow db_dir

			stateDB, err := openDBM(cfg)
			require.NoError(t, err)
			stateStore := state.NewStore(stateDB, state.StoreOptions{})
			valSet, _ := types.RandValidatorSet(1, 10)
			st := state.State{
				ChainID: "test-chain", InitialHeight: 1, LastBlockHeight: 9,
				LastValidators: valSet, Validators: valSet, NextValidators: valSet,
				LastHeightValidatorsChanged: 1,
				ConsensusParams:             *types.DefaultConsensusParams(), LastHeightConsensusParamsChanged: 10,
			}
			st.ConsensusParams.Version.App, st.Version.Consensus.App = tc.last, tc.last
			require.NoError(t, stateStore.Save(st))
			st.LastBlockHeight, st.LastHeightConsensusParamsChanged = 10, 11
			st.ConsensusParams.Version.App, st.Version.Consensus.App = tc.next, tc.next
			require.NoError(t, stateStore.Save(st))
			require.NoError(t, stateStore.Close())

			appDB, err := db.NewDB("application", db.GoLevelDBBackend, filepath.Join(cfg.RootDir, "data"))
			require.NoError(t, err)
			ms := rootmulti.NewStore(appDB, log.NewNopLogger(), metrics.NewNoOpMetrics())
			ms.MountStoreWithDB(storetypes.NewKVStoreKey("test"), storetypes.StoreTypeIAVL, nil)
			require.NoError(t, ms.LoadLatestVersion())
			require.NoError(t, ms.SetInitialVersion(tc.appHeight))
			ms.Commit()
			require.NoError(t, appDB.Close())

			got, ok, err := previousAppVersion(cfg, db.GoLevelDBBackend, versions, tc.next)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.want != 0, ok)
		})
	}

	t.Run("no state", func(t *testing.T) {
		cfg := cmtcfg.DefaultConfig()
		cfg.SetRoot(t.TempDir())
		_, ok, err := previousAppVersion(cfg, db.GoLevelDBBackend, versions, 4)
		require.NoError(t, err)
		require.False(t, ok)
	})
}
