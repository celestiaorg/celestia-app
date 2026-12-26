package cmd

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	cometbftdb "github.com/cometbft/cometbft-db"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/state"
	"github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestCheckRollbackAppVersion(t *testing.T) {
	tests := []struct {
		name    string
		version uint64 // 0 means no state
		wantErr string
	}{
		{name: "no state"},
		{name: "older", version: appconsts.Version - 1, wantErr: fmt.Sprintf("passthrough v%d rollback", appconsts.Version-1)},
		{name: "native", version: appconsts.Version},
		{name: "newer", version: appconsts.Version + 1, wantErr: "newer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cmtcfg.DefaultConfig()
			cfg.SetRoot(t.TempDir())
			if tc.version != 0 {
				saveStateAppVersion(t, cfg, tc.version)
			}

			sctx := server.NewDefaultContext()
			sctx.Config = cfg
			cmd := &cobra.Command{}
			cmd.SetContext(context.WithValue(context.Background(), server.ServerContextKey, sctx))

			err := checkRollbackAppVersion(cmd, nil)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestCheckPassthroughRollback(t *testing.T) {
	v := appconsts.Version
	rootCmd := &cobra.Command{Use: "celestia-appd"}
	rootCmd.PersistentFlags().String("home", "", "")
	rootCmd.PersistentFlags().String("log_level", "", "")
	rootCmd.PersistentFlags().Bool("trace", false, "")
	run := func(*cobra.Command, []string) {}
	keysCmd := &cobra.Command{Use: "keys"}
	keysCmd.AddCommand(&cobra.Command{Use: "show", Run: run})
	rootCmd.AddCommand(&cobra.Command{Use: "rollback", Run: run}, &cobra.Command{Use: "status", Run: run}, keysCmd)
	tests := []struct {
		name    string
		version uint64 // 0 means no state
		args    []string
		wantErr string
	}{
		{name: "no state", args: []string{fmt.Sprintf("v%d", v-1), "rollback"}},
		{name: "same version", version: v - 1, args: []string{fmt.Sprintf("v%d", v-1), "rollback"}},
		{name: "other version", version: v, args: []string{fmt.Sprintf("v%d", v-1), "rollback", "--height", "5"}, wantErr: fmt.Sprintf("node is on app version %d, not %d", v, v-1)},
		{name: "no v prefix", version: v, args: []string{fmt.Sprint(v - 1), "rollback"}, wantErr: "not"},
		{name: "flag with value first", version: v, args: []string{fmt.Sprintf("v%d", v-1), "--log_level", "info", "rollback"}, wantErr: "not"},
		{name: "flag with = first", version: v, args: []string{fmt.Sprintf("v%d", v-1), "--log_level=info", "rollback"}, wantErr: "not"},
		{name: "bool flag first", version: v, args: []string{fmt.Sprintf("v%d", v-1), "--trace", "rollback"}, wantErr: "not"},
		{name: "rollback as an argument", version: v, args: []string{fmt.Sprintf("v%d", v-1), "keys", "show", "rollback"}},
		{name: "rollback as a flag value", version: v, args: []string{fmt.Sprintf("v%d", v-1), "--home", "rollback", "status"}},
		{name: "other command", version: v, args: []string{fmt.Sprintf("v%d", v-1), "status"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cmtcfg.DefaultConfig()
			cfg.SetRoot(t.TempDir())
			if tc.version != 0 {
				saveStateAppVersion(t, cfg, tc.version)
			}

			err := checkPassthroughRollback(rootCmd, cfg.RootDir, tc.args)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	t.Run("db_dir from config.toml", func(t *testing.T) {
		cfg := cmtcfg.DefaultConfig()
		cfg.SetRoot(t.TempDir())
		cfg.DBPath = "custom"
		cmtcfg.EnsureRoot(cfg.RootDir)
		cmtcfg.WriteConfigFile(filepath.Join(cfg.RootDir, "config", "config.toml"), cfg)
		saveStateAppVersion(t, cfg, v)

		require.ErrorContains(t, checkPassthroughRollback(rootCmd, cfg.RootDir, []string{fmt.Sprintf("v%d", v-1), "rollback"}), "not")
	})

	t.Run("home flag", func(t *testing.T) {
		defaultCfg, otherCfg := cmtcfg.DefaultConfig(), cmtcfg.DefaultConfig()
		defaultCfg.SetRoot(t.TempDir())
		otherCfg.SetRoot(t.TempDir())
		saveStateAppVersion(t, defaultCfg, v)
		saveStateAppVersion(t, otherCfg, v-1)
		defaultHome, otherHome := defaultCfg.RootDir, otherCfg.RootDir
		current, old := fmt.Sprintf("v%d", v), fmt.Sprintf("v%d", v-1)

		require.NoError(t, checkPassthroughRollback(rootCmd, defaultHome, []string{old, "--home", otherHome, "rollback"}))
		require.NoError(t, checkPassthroughRollback(rootCmd, defaultHome, []string{old, "rollback", "--height", "5", "--home=" + otherHome}))
		require.ErrorContains(t, checkPassthroughRollback(rootCmd, defaultHome, []string{current, "--trace", "--home", otherHome, "rollback"}), "not")
	})
}

// saveStateAppVersion sets the app version of the CometBFT state, creating a minimal state if there is none.
func saveStateAppVersion(t *testing.T, cfg *cmtcfg.Config, version uint64) {
	t.Helper()
	db, err := cometbftdb.NewDB("state", cometbftdb.BackendType(cfg.DBBackend), cfg.DBDir())
	require.NoError(t, err)
	stateStore := state.NewStore(db, state.StoreOptions{})
	defer func() { require.NoError(t, stateStore.Close()) }()

	st, err := stateStore.Load()
	require.NoError(t, err)
	if st.IsEmpty() {
		valSet, _ := types.RandValidatorSet(1, 10)
		st = state.State{
			ChainID:                          "test-chain",
			InitialHeight:                    1,
			LastValidators:                   valSet,
			Validators:                       valSet,
			NextValidators:                   valSet,
			LastHeightValidatorsChanged:      1,
			ConsensusParams:                  *types.DefaultConsensusParams(),
			LastHeightConsensusParamsChanged: 1,
		}
	}
	st.Version.Consensus.App = version
	require.NoError(t, stateStore.Save(st))
}
