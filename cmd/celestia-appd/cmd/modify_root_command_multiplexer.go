//go:build multiplexer

package cmd

import (
	"fmt"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/internal/embedding"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/abci"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/appd"
	multiplexer "github.com/celestiaorg/celestia-app/v13/multiplexer/cmd"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/cosmos/cosmos-sdk/client/flags"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/spf13/cobra"
)

// v2UpgradeHeight is the block height at which the v2 upgrade occurred.
// this can be overridden at build time using ldflags:
// -ldflags="-X 'github.com/celestiaorg/celestia-app/v13/cmd/celestia-appd/cmd.v2UpgradeHeight=2585031'" for mocha
// -ldflags="-X 'github.com/celestiaorg/celestia-app/v13/cmd/celestia-appd/cmd.v2UpgradeHeight=2371495'" for mainnet
var v2UpgradeHeight = ""

var defaultArgs = []string{
	"--with-tendermint=false",
	"--transport=grpc",
}

// interBlockCacheOffArgs disables the SDK inter-block cache for the embedded
// v4-v8 apps. Appended after the operator's own args, it overrides an
// explicit --inter-block-cache=true.
var interBlockCacheOffArgs = append([]string{"--inter-block-cache=false"}, defaultArgs...)

// interBlockCacheOnArgs forces the inter-block cache on for the embedded v3
// app. v3's upgrade-height Commit reloads the store mid-commit and relies on
// the cache to preserve the upgrade block's writes; running v3 with the cache
// disabled discards those writes and forks replay. See issue #7770.
var interBlockCacheOnArgs = append([]string{"--inter-block-cache=true"}, defaultArgs...)

// unsupportedFlags returns the start flags that the embedded app for appVersion
// doesn't define. TestUnsupportedFlagsMatchEmbeddedBinaries checks this table
// against every current start flag and embedded binary when either changes.
func unsupportedFlags(appVersion uint64) map[string]struct{} {
	result := map[string]struct{}{}
	if appVersion <= 11 {
		result[DynamicTimeoutCommitFlag] = struct{}{}
	}
	if appVersion <= 9 {
		result[flagOTelEndpoint] = struct{}{}
		result[FlagFibrePromiseCache] = struct{}{}
		result[FlagPrivValGRPCAllowInsecure] = struct{}{}
	}
	if appVersion <= 5 {
		result[bypassOverridesFlagKey] = struct{}{}
		result[DelayedPrecommitTimeoutFlag] = struct{}{}
	}
	if appVersion <= 3 {
		result[flags.FlagLogNoColor] = struct{}{}
		result[server.FlagMempoolMaxTxs] = struct{}{}
		result[server.FlagQueryGasLimit] = struct{}{}
		result[server.FlagShutdownGrace] = struct{}{}
		result["with-comet"] = struct{}{}
	}
	return result
}

// embeddedVersions returns the embedded celestia-app binaries and the app
// versions each one serves. App versions above the highest one run natively.
func embeddedVersions() abci.Versions {
	v3Tag, v3CompressedBinary, err := embedding.CelestiaAppV3()
	if err != nil {
		panic(err)
	}

	appdV3, err := appd.New(v3Tag, v3CompressedBinary)
	if err != nil {
		panic(err)
	}

	v4Tag, v4CompressedBinary, err := embedding.CelestiaAppV4()
	if err != nil {
		panic(err)
	}

	appdV4, err := appd.New(v4Tag, v4CompressedBinary)
	if err != nil {
		panic(err)
	}

	v5Tag, v5CompressedBinary, err := embedding.CelestiaAppV5()
	if err != nil {
		panic(err)
	}

	appdV5, err := appd.New(v5Tag, v5CompressedBinary)
	if err != nil {
		panic(err)
	}

	v6Tag, v6CompressedBinary, err := embedding.CelestiaAppV6()
	if err != nil {
		panic(err)
	}

	appdV6, err := appd.New(v6Tag, v6CompressedBinary)
	if err != nil {
		panic(err)
	}

	v7Tag, v7CompressedBinary, err := embedding.CelestiaAppV7()
	if err != nil {
		panic(err)
	}

	appdV7, err := appd.New(v7Tag, v7CompressedBinary)
	if err != nil {
		panic(err)
	}

	v8Tag, v8CompressedBinary, err := embedding.CelestiaAppV8()
	if err != nil {
		panic(err)
	}

	appdV8, err := appd.New(v8Tag, v8CompressedBinary)
	if err != nil {
		panic(err)
	}

	v9Tag, v9CompressedBinary, err := embedding.CelestiaAppV9()
	if err != nil {
		panic(err)
	}

	appdV9, err := appd.New(v9Tag, v9CompressedBinary)
	if err != nil {
		panic(err)
	}

	v10Tag, v10CompressedBinary, err := embedding.CelestiaAppV10()
	if err != nil {
		panic(err)
	}

	appdV10, err := appd.New(v10Tag, v10CompressedBinary)
	if err != nil {
		panic(err)
	}

	v11Tag, v11CompressedBinary, err := embedding.CelestiaAppV11()
	if err != nil {
		panic(err)
	}

	appdV11, err := appd.New(v11Tag, v11CompressedBinary)
	if err != nil {
		panic(err)
	}

	v12Tag, v12CompressedBinary, err := embedding.CelestiaAppV12()
	if err != nil {
		panic(err)
	}

	appdV12, err := appd.New(v12Tag, v12CompressedBinary)
	if err != nil {
		panic(err)
	}

	v3Args := interBlockCacheOnArgs
	if v2UpgradeHeight != "" && v2UpgradeHeight != "0" {
		v3Args = append(v3Args, "--v2-upgrade-height="+v2UpgradeHeight)
	}

	// v4 and v5 hard-fail on startup if minimum-gas-prices is empty (their
	// cosmos-sdk fork requires it), unlike v3 (allowed empty) and v6+ (fall
	// back to a hardcoded default). Pin the era's default so nodes syncing
	// from genesis with an old app.toml don't get stuck at the v3->v4
	// upgrade height. The value only affects local mempool filtering while
	// replaying historical blocks, so overriding is harmless.
	legacyMinGasPricesArgs := append([]string{
		fmt.Sprintf("--minimum-gas-prices=%v%s", appconsts.LegacyDefaultMinGasPrice, appconsts.BondDenom),
	}, interBlockCacheOffArgs...)

	// celestia-app v3 serves app versions 1, 2 and 3: it performs the v1 -> v2
	// upgrade itself at --v2-upgrade-height and the v2 -> v3 upgrade via the
	// signal module. Register all three explicitly so that GetForAppVersion
	// never has to guess. The multiplexer keeps the v3 process running across
	// these switches because they share the same Appd instance.
	versions, err := abci.NewVersions(
		abci.Version{
			Appd:        appdV3,
			ABCIVersion: abci.ABCIClientVersion1,
			AppVersion:  1,
			StartArgs:   v3Args,
		}, abci.Version{
			Appd:        appdV3,
			ABCIVersion: abci.ABCIClientVersion1,
			AppVersion:  2,
			StartArgs:   v3Args,
		}, abci.Version{
			Appd:        appdV3,
			ABCIVersion: abci.ABCIClientVersion1,
			AppVersion:  3,
			StartArgs:   v3Args,
		}, abci.Version{
			Appd:        appdV4,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  4,
			StartArgs:   legacyMinGasPricesArgs,
		}, abci.Version{
			Appd:        appdV5,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  5,
			StartArgs:   legacyMinGasPricesArgs,
		}, abci.Version{
			Appd:        appdV6,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  6,
			StartArgs:   interBlockCacheOffArgs,
		}, abci.Version{
			Appd:        appdV7,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  7,
			StartArgs:   interBlockCacheOffArgs,
		}, abci.Version{
			Appd:        appdV8,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  8,
			StartArgs:   interBlockCacheOffArgs,
		}, abci.Version{
			Appd:        appdV9,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  9,
			StartArgs:   defaultArgs,
		}, abci.Version{
			Appd:        appdV10,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  10,
			StartArgs:   defaultArgs,
		}, abci.Version{
			Appd:        appdV11,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  11,
			StartArgs:   defaultArgs,
		}, abci.Version{
			Appd:        appdV12,
			ABCIVersion: abci.ABCIClientVersion2,
			AppVersion:  12,
			StartArgs:   defaultArgs,
		})
	if err != nil {
		panic(err)
	}
	for i := range versions {
		versions[i].UnsupportedFlags = unsupportedFlags(versions[i].AppVersion)
	}

	return versions
}

// modifyRootCommand enhances the root command with the pass through and multiplexer.
func modifyRootCommand(rootCommand *cobra.Command) {
	versions := embeddedVersions()

	rootCommand.AddCommand(
		multiplexer.NewPassthroughCmd(versions),
	)

	// Add the following commands to the rootCommand: start, tendermint, export, version, and rollback and wire multiplexer.
	server.AddCommandsWithStartCmdOptions(
		rootCommand,
		app.NodeHome,
		NewAppServer,
		appExporter,
		server.StartCmdOptions{
			AddFlags:            addStartFlags,
			StartCommandHandler: multiplexer.New(versions, rootCommand),
		},
	)
}
