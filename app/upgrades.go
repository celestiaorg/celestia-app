package app

import (
	"context"
	"fmt"
	"slices"

	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	blobkeeper "github.com/celestiaorg/celestia-app/v13/x/blob/keeper"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	minfeetypes "github.com/celestiaorg/celestia-app/v13/x/minfee/types"
	pqaccounttypes "github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/module"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	paramstypes "github.com/cosmos/cosmos-sdk/x/params/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	ibctransfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	ibcclienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	ibcconnectiontypes "github.com/cosmos/ibc-go/v8/modules/core/03-connection/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
)

// RegisterUpgradeHandlers is used for registering any on-chain upgrades.
func (app App) RegisterUpgradeHandlers() {
	for _, subspace := range app.ParamsKeeper.GetSubspaces() {
		var keyTable paramstypes.KeyTable
		var set bool

		switch subspace.Name() {
		case authtypes.ModuleName:
			keyTable, set = authtypes.ParamKeyTable(), true //nolint:staticcheck
		case banktypes.ModuleName:
			keyTable, set = banktypes.ParamKeyTable(), true //nolint:staticcheck
		case stakingtypes.ModuleName:
			keyTable, set = stakingtypes.ParamKeyTable(), true //nolint:staticcheck
		case minttypes.ModuleName:
			keyTable, set = minttypes.ParamKeyTable(), true //nolint:staticcheck
		case distrtypes.ModuleName:
			keyTable, set = distrtypes.ParamKeyTable(), true //nolint:staticcheck
		case slashingtypes.ModuleName:
			keyTable, set = slashingtypes.ParamKeyTable(), true //nolint:staticcheck
		case govtypes.ModuleName:
			keyTable, set = govv1.ParamKeyTable(), true //nolint:staticcheck
		case ibcexported.ModuleName:
			keyTable, set = ibcclienttypes.ParamKeyTable(), true
			keyTable.RegisterParamSet(&ibcconnectiontypes.Params{})
		case ibctransfertypes.ModuleName:
			keyTable, set = ibctransfertypes.ParamKeyTable(), true //nolint:staticcheck
		case icahosttypes.SubModuleName:
			keyTable, set = icahosttypes.ParamKeyTable(), true //nolint:staticcheck
		case blobtypes.ModuleName:
			keyTable, set = blobtypes.ParamKeyTable(), true //nolint:staticcheck
		case minfeetypes.ModuleName:
			keyTable, set = minfeetypes.ParamKeyTable(), true //nolint:staticcheck
		default:
			set = false
		}

		if !subspace.HasKeyTable() && set {
			subspace.WithKeyTable(keyTable)
		}
	}

	upgradeName := fmt.Sprintf("v%d", appconsts.Version)
	app.UpgradeKeeper.SetUpgradeHandler(
		upgradeName,
		func(ctx context.Context, _ upgradetypes.Plan, fromVM module.VersionMap) (module.VersionMap, error) {
			sdkCtx := sdk.UnwrapSDKContext(ctx)
			sdkCtx.Logger().Info("running upgrade handler", "upgrade-name", upgradeName)
			// x/signal lets a chain at app version 11 upgrade straight to 13,
			// skipping the v12 upgrade on the v12.x branch. Run v12's steps
			// only then: repeating the rescale after v12 would undo governance
			// changes. x/fibre's consensus version became 2 at v12.
			skippedV12 := fromVM[fibretypes.ModuleName] < 2
			if skippedV12 {
				// Guarantee the blob params store key so that
				// BlobKeeper.GetParams needs no legacy subspace fallback.
				blobMigrator := blobkeeper.NewMigrator(app.BlobKeeper)
				if err := blobMigrator.EnsureParams(sdkCtx); err != nil {
					return nil, fmt.Errorf("failed to ensure blob params: %w", err)
				}
			}
			// x/zkism is removed in v13. The store loader deletes its store;
			// drop its entry from the module version map too, so queries stop
			// reporting it.
			app.deleteModuleVersion(sdkCtx, zkismStoreKey)
			versionMap, err := app.ModuleManager.RunMigrations(ctx, app.configurator, fromVM)
			if err != nil {
				return nil, err
			}
			if skippedV12 {
				// After migrations, so no migration can overwrite the rescaled params.
				if err := app.rescaleForBlockInterval(sdkCtx); err != nil {
					return nil, fmt.Errorf("failed to rescale block-count parameters: %w", err)
				}
			}
			// A solo machine client is controlled by one classical key, so a
			// quantum attacker could forge its packets. Existing solo machine
			// clients become Unauthorized; governance can allow the type again.
			clientParams := app.IBCKeeper.ClientKeeper.GetParams(sdkCtx)
			clientParams.AllowedClients = slices.DeleteFunc(clientParams.AllowedClients, func(clientType string) bool {
				return clientType == ibcexported.Solomachine
			})
			app.IBCKeeper.ClientKeeper.SetParams(sdkCtx, clientParams)
			app.setKeyRotationFeePool(sdkCtx)
			return versionMap, nil
		},
	)

	upgradeInfo, err := app.UpgradeKeeper.ReadUpgradeInfoFromDisk()
	if err != nil {
		panic(err)
	}
	if upgradeInfo.Name == upgradeName && !app.UpgradeKeeper.IsSkipHeight(upgradeInfo.Height) { //nolint:staticcheck
		app.SetStoreLoader(v13StoreLoader(upgradeInfo.Height))
	}
}

// zkismStoreKey is the store and module name of x/zkism, removed in v13.
const zkismStoreKey = "zkism"

// v13StoreLoader applies the v13 store changes when the next block runs the
// v13 upgrade. It adds the x/pqaccount store unless the last commit already has
// it: on a chain whose app version 12 blocks ran on this binary, and at later
// upgrades, because upgradeName follows appconsts.Version. Adding an existing
// store fails to load. It deletes the x/zkism store if the last commit still
// has it; the store only deletes a mounted store, so the loader mounts the
// zkism key for this load and the next commit drops it. RunMigrations then runs
// InitGenesis for x/pqaccount with the default params, so ML-DSA-65 keys stay
// disabled.
func v13StoreLoader(upgradeHeight int64) baseapp.StoreLoader {
	return func(ms storetypes.CommitMultiStore) error {
		last := ms.LastCommitID().Version
		if upgradeHeight != last+1 {
			return ms.LoadLatestVersion()
		}
		hasPqAccount, err := hasStore(ms, last, pqaccounttypes.StoreKey)
		if err != nil {
			return err
		}
		hasZkism, err := hasStore(ms, last, zkismStoreKey)
		if err != nil {
			return err
		}
		upgrades := &storetypes.StoreUpgrades{}
		if !hasPqAccount {
			upgrades.Added = []string{pqaccounttypes.StoreKey}
		}
		if hasZkism {
			ms.MountStoreWithDB(storetypes.NewKVStoreKey(zkismStoreKey), storetypes.StoreTypeIAVL, nil)
			upgrades.Deleted = []string{zkismStoreKey}
		}
		if len(upgrades.Added) == 0 && len(upgrades.Deleted) == 0 {
			return ms.LoadLatestVersion()
		}
		return ms.LoadLatestVersionAndUpgrade(upgrades)
	}
}

// hasStore reports whether the commit at version has a store named name.
func hasStore(ms storetypes.CommitMultiStore, version int64, name string) (bool, error) {
	rs, ok := ms.(interface {
		GetCommitInfo(int64) (*storetypes.CommitInfo, error)
	})
	if !ok {
		return false, fmt.Errorf("multistore %T cannot report its stores", ms)
	}
	info, err := rs.GetCommitInfo(version)
	if err != nil {
		return false, err
	}
	for _, store := range info.StoreInfos {
		if store.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// setKeyRotationFeePool makes sure that the key rotation fee pool address, new
// in v13, holds a module account. Before v13 the address could receive coins,
// which creates an account of another type. The account number and the balance
// do not change.
func (app App) setKeyRotationFeePool(ctx sdk.Context) {
	addr, permissions := app.AccountKeeper.GetModuleAddressAndPermissions(stakingtypes.KeyRotationFeePoolName)
	account := app.AccountKeeper.GetAccount(ctx, addr)
	if _, ok := account.(sdk.ModuleAccountI); !ok && account != nil {
		base := authtypes.NewBaseAccount(addr, nil, account.GetAccountNumber(), account.GetSequence())
		app.AccountKeeper.SetModuleAccount(ctx, authtypes.NewModuleAccount(base, stakingtypes.KeyRotationFeePoolName, permissions...))
		return
	}
	// GetModuleAccount creates the account if it does not exist.
	app.AccountKeeper.GetModuleAccount(ctx, stakingtypes.KeyRotationFeePoolName)
}

// deleteModuleVersion removes name from the x/upgrade module version map.
func (app App) deleteModuleVersion(ctx sdk.Context, name string) {
	store := ctx.KVStore(app.keys[upgradetypes.StoreKey])
	store.Delete(append([]byte{upgradetypes.VersionMapByte}, name...))
}

// rescaleForBlockInterval sets the parameters whose meaning depends on the
// block time to their values for v12's 0.8s blocks.
func (app App) rescaleForBlockInterval(ctx sdk.Context) error {
	consensusParams, err := app.ConsensusKeeper.ParamsStore.Get(ctx)
	if err != nil {
		return err
	}
	_, consensusParams.Evidence.MaxAgeNumBlocks = appconsts.GetEvidenceAgeLimits(ctx.ChainID(), appconsts.Version)
	if appconsts.CortoV12Active(ctx.ChainID(), appconsts.Version) {
		consensusParams.Evidence.MaxAgeDuration = appconsts.CortoMaxAgeDuration
	}
	if err := app.ConsensusKeeper.ParamsStore.Set(ctx, consensusParams); err != nil {
		return err
	}

	slashingParams, err := app.SlashingKeeper.GetParams(ctx)
	if err != nil {
		return err
	}
	slashingParams.SignedBlocksWindow = appconsts.SignedBlocksWindow
	if err := app.SlashingKeeper.SetParams(ctx, slashingParams); err != nil {
		return err
	}

	stakingParams, err := app.StakingKeeper.GetParams(ctx)
	if err != nil {
		return err
	}
	stakingParams.HistoricalEntries = appconsts.HistoricalEntries
	if appconsts.CortoV12Active(ctx.ChainID(), appconsts.Version) {
		stakingParams.UnbondingTime = appconsts.CortoUnbondingTime
	}
	if err := app.StakingKeeper.SetParams(ctx, stakingParams); err != nil {
		return err
	}

	fibreParams := app.FibreKeeper.GetParams(ctx)
	fibreParams.PaymentPromiseHeightWindow = fibretypes.DefaultPaymentPromiseHeightWindow
	app.FibreKeeper.SetParams(ctx, fibreParams)

	connectionParams := app.IBCKeeper.ConnectionKeeper.GetParams(ctx)
	connectionParams.MaxExpectedTimePerBlock = uint64(appconsts.MaxExpectedTimePerBlock.Nanoseconds())
	app.IBCKeeper.ConnectionKeeper.SetParams(ctx, connectionParams)

	ctx.Logger().Info("rescaled block-count parameters for 0.8s blocks",
		"max_age_num_blocks", consensusParams.Evidence.MaxAgeNumBlocks,
		"signed_blocks_window", appconsts.SignedBlocksWindow,
		"historical_entries", appconsts.HistoricalEntries,
		"payment_promise_height_window", fibretypes.DefaultPaymentPromiseHeightWindow,
		"max_expected_time_per_block", appconsts.MaxExpectedTimePerBlock)
	return nil
}
