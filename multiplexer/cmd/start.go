package cmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"cosmossdk.io/log"
	"cosmossdk.io/store/rootmulti"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/abci"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/appd"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/internal"
	dbm "github.com/cometbft/cometbft-db"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/state"
	db "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	"github.com/cosmos/cosmos-sdk/server/types"
	"github.com/spf13/pflag"
	tmnode "github.com/tendermint/tendermint/node"
	tmtypes "github.com/tendermint/tendermint/types"
)

func start(versions abci.Versions, svrCtx *server.Context, clientCtx client.Context, appCreator types.AppCreator, startFlags *pflag.FlagSet) error {
	svrCfg, err := getAndValidateConfig(svrCtx)
	if err != nil {
		return err
	}

	chainID, appVersion, err := getState(svrCtx.Config)
	if err != nil {
		return fmt.Errorf("failed to get current app state: %w", err)
	}

	svrCtx.Logger.Info("initializing multiplexer", "app_version", appVersion, "chain_id", chainID)
	previousVersion, startWithPrevious, err := previousAppVersion(svrCtx.Config, server.GetAppDBBackend(svrCtx.Viper), versions, appVersion)
	if err != nil {
		svrCtx.Logger.Warn("failed to check whether the last block switched the app version", "err", err)
	}
	oldestVersion := appVersion
	if startWithPrevious {
		oldestVersion = previousVersion
	}
	pruneStaleBinaries(versions, oldestVersion, svrCtx.Logger)

	multiplexer, err := abci.NewMultiplexer(svrCtx, svrCfg, clientCtx, appCreator, versions, chainID, appVersion, startFlags)
	if err != nil {
		return err
	}
	if startWithPrevious {
		multiplexer.StartWithPreviousApp(previousVersion)
	}

	defer func() {
		if err := multiplexer.Stop(); err != nil {
			svrCtx.Logger.Error("failed to stop multiplexer", "err", err)
		}
	}()

	// Start will either start the latest app natively, or an embedded app if one is specified.
	if err := multiplexer.Start(); err != nil {
		return fmt.Errorf("failed to start multiplexer: %w", err)
	}

	return nil
}

// pruneStaleBinaries removes extracted binaries the node no longer runs: those
// no longer embedded and those used only by app versions below appVersion.
// Lazy extraction recreates a removed binary if a rollback or passthrough
// needs it.
func pruneStaleBinaries(versions abci.Versions, appVersion uint64, logger log.Logger) {
	removed, err := appd.PruneStaleBinaries(binariesToKeep(versions, appVersion))
	if err != nil {
		logger.Warn("failed to remove stale embedded binaries", "err", err)
	}
	for _, dir := range removed {
		logger.Info("removed stale embedded binary", "dir", dir)
	}
}

// getState opens the db and fetches the existing state.
func getState(cfg *cmtcfg.Config) (chainId string, appVersion uint64, err error) {
	db, err := openDBM(cfg)
	if err != nil {
		return "", 0, err
	}
	defer db.Close()

	genVer, err := internal.GetGenesisVersion(cfg.GenesisFile())
	if err != nil {
		// fallback to latest version if the genesis version doesn't exist
		if errors.Is(err, internal.ErrGenesisNotFound) {
			s, _, err := node.LoadStateFromDBOrGenesisDocProvider(db, internal.GetGenDocProvider(cfg))
			return s.ChainID, s.Version.Consensus.App, err
		}

		return "", 0, err
	}

	switch genVer {
	case internal.GenesisVersion1:
		s, _, err := tmnode.LoadStateFromDBOrGenesisDocProvider(
			db,
			func() (*tmtypes.GenesisDoc, error) {
				return tmtypes.GenesisDocFromFile(cfg.GenesisFile())
			},
		)
		if err != nil {
			return "", 0, err
		}

		appVersion = s.Version.Consensus.App
		chainId = s.ChainID

	case internal.GenesisVersion2:
		s, _, err := node.LoadStateFromDBOrGenesisDocProvider(db, internal.GetGenDocProvider(cfg))
		if err != nil {
			return "", 0, err
		}

		appVersion = s.Version.Consensus.App
		chainId = s.ChainID
	}

	return chainId, appVersion, nil
}

// previousAppVersion returns the app version of the last block, and true, if
// an embedded binary ran that block, the block switched to appVersion, and the
// app that serves appVersion has not committed a block yet.
func previousAppVersion(cfg *cmtcfg.Config, appDBBackend db.BackendType, versions abci.Versions, appVersion uint64) (uint64, bool, error) {
	next, err := versions.GetForAppVersion(appVersion)
	if err != nil && !errors.Is(err, abci.ErrNoVersionFound) { // ErrNoVersionFound means the native app
		return 0, false, nil // reported by the multiplexer
	}

	stateDB, err := openDBM(cfg)
	if err != nil {
		return 0, false, err
	}
	defer stateDB.Close()
	stateStore := state.NewStore(stateDB, state.StoreOptions{})
	st, err := stateStore.Load()
	if err != nil {
		return 0, false, fmt.Errorf("load CometBFT state: %w", err)
	}
	if st.LastBlockHeight == 0 {
		return 0, false, nil
	}
	params, err := stateStore.LoadConsensusParams(st.LastBlockHeight)
	if err != nil {
		return 0, false, err
	}
	previous, err := versions.GetForAppVersion(params.Version.App)
	if err != nil || previous.AppVersion >= appVersion || previous.Appd == nil || previous.Appd == next.Appd {
		return 0, false, nil
	}

	// The app DB does not follow db_dir from config.toml.
	appDB, err := db.NewDB("application", appDBBackend, filepath.Join(cfg.RootDir, "data"))
	if err != nil {
		return 0, false, err
	}
	defer appDB.Close()
	if rootmulti.GetLatestVersion(appDB) != st.LastBlockHeight {
		return 0, false, nil
	}
	return previous.AppVersion, true, nil
}

func getAndValidateConfig(svrCtx *server.Context) (serverconfig.Config, error) {
	config, err := serverconfig.GetConfig(svrCtx.Viper)
	if err != nil {
		return config, err
	}

	if err := config.ValidateBasic(); err != nil {
		return config, err
	}

	if strings.TrimSpace(svrCtx.Config.RPC.GRPCListenAddress) == "" {
		return config, fmt.Errorf("must set the RPC GRPC listen address in config.toml (grpc_laddr) or by flag (--rpc.grpc_laddr)")
	}

	return config, nil
}

func openDBM(cfg *cmtcfg.Config) (dbm.DB, error) {
	return dbm.NewDB("state", dbm.BackendType(cfg.DBBackend), cfg.DBDir())
}

// binariesToKeep returns the embedded binaries used by appVersion or a later
// app version. A binary shared by several app versions is kept while any of
// them is at or above appVersion.
func binariesToKeep(versions abci.Versions, appVersion uint64) []string {
	keep := make([]string, 0, len(versions))
	for _, version := range versions {
		if version.Appd != nil && version.AppVersion >= appVersion {
			keep = append(keep, version.Appd.Version())
		}
	}
	return keep
}
