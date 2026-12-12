package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/math"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	blobtypes "github.com/celestiaorg/celestia-app/v13/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	tmdb "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	solomachine "github.com/cosmos/ibc-go/v8/modules/light-clients/06-solomachine"
	"github.com/stretchr/testify/require"
)

func TestUpgrades(t *testing.T) {
	t.Run("app.New() should register a v13 upgrade handler", func(t *testing.T) {
		logger := log.NewNopLogger()
		db := tmdb.NewMemDB()
		traceStore := &NoopWriter{}
		delayedPrecommitTimeout := time.Second
		appOptions := NoopAppOptions{}

		testApp := app.New(logger, db, traceStore, delayedPrecommitTimeout, 0, appOptions, baseapp.SetChainID(testfactory.ChainID))

		// v11 and v12 are released from the v11.x and v12.x branches, which own
		// their upgrades.
		require.False(t, testApp.UpgradeKeeper.HasHandler("v11"))
		require.False(t, testApp.UpgradeKeeper.HasHandler("v12"))
		require.True(t, testApp.UpgradeKeeper.HasHandler("v13"))
	})
}

// TestUpgradeFromV11PreservesState checks that upgrading from v11 straight to
// v13 runs the v12 upgrade's steps: it rescales the block-count parameters for
// 0.8s blocks, runs module migrations and doesn't repeat the v10 upgrade's
// state changes.
func TestUpgradeFromV11PreservesState(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	seedV10BlockCountParams(t, testApp, ctx)

	fibreAddress := testApp.AccountKeeper.GetModuleAddress(fibretypes.ModuleName)
	fibreAccount := testApp.AccountKeeper.GetModuleAccount(ctx, fibretypes.ModuleName)
	consensusParams, err := testApp.ConsensusKeeper.ParamsStore.Get(ctx)
	require.NoError(t, err)
	slashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	stakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	fibreParams := testApp.FibreKeeper.GetParams(ctx)
	moduleVersions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)

	require.NoError(t, upgradeFromV11(t, testApp, ctx))

	require.Equal(t, fibreAccount.GetAccountNumber(), testApp.AccountKeeper.GetAccount(ctx, fibreAddress).GetAccountNumber())
	gotModuleVersions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.Equal(t, moduleVersions, gotModuleVersions)

	// Each rescaled parameter is v10 x3.25 (MaxAgeNumBlocks: 337h / 1.2s);
	// nothing else in its params changes.
	consensusParams.Evidence.MaxAgeNumBlocks = 1_011_000
	gotConsensusParams, err := testApp.ConsensusKeeper.ParamsStore.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, consensusParams, gotConsensusParams)
	slashingParams.SignedBlocksWindow = 32_500
	gotSlashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	require.Equal(t, slashingParams, gotSlashingParams)
	stakingParams.HistoricalEntries = 32_500
	gotStakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	require.Equal(t, stakingParams, gotStakingParams)
	fibreParams.PaymentPromiseHeightWindow = 3_250
	require.Equal(t, fibreParams, testApp.FibreKeeper.GetParams(ctx))
	require.Equal(t, uint64((4 * time.Second).Nanoseconds()), testApp.IBCKeeper.ConnectionKeeper.GetParams(ctx).MaxExpectedTimePerBlock)
}

// TestUpgradeFromV11SetsBlobParams checks that upgrading from v11 copies the blob
// params from the legacy subspace when the blob store has none, so
// BlobKeeper.GetParams needs no legacy fallback.
func TestUpgradeFromV11SetsBlobParams(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	legacyParams := blobtypes.NewParams(blobtypes.DefaultGasPerBlobByte, 64)
	testApp.BlobKeeper.SetParamsLegacy(ctx, legacyParams)
	blobStore := ctx.KVStore(testApp.GetKey(blobtypes.StoreKey))
	blobStore.Delete([]byte(blobtypes.ParamsKey))

	require.NoError(t, upgradeFromV11(t, testApp, ctx))

	require.True(t, blobStore.Has([]byte(blobtypes.ParamsKey)))
	require.Equal(t, legacyParams, testApp.BlobKeeper.GetParams(ctx))
}

// TestUpgradeFromV11KeepsBlobParams checks that upgrading from v11 does not replace
// blob params that are already in the blob store.
func TestUpgradeFromV11KeepsBlobParams(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	testApp.BlobKeeper.SetParamsLegacy(ctx, blobtypes.NewParams(blobtypes.DefaultGasPerBlobByte, 64))
	params := blobtypes.NewParams(blobtypes.DefaultGasPerBlobByte, 32)
	testApp.BlobKeeper.SetParams(ctx, params)

	require.NoError(t, upgradeFromV11(t, testApp, ctx))

	require.Equal(t, params, testApp.BlobKeeper.GetParams(ctx))
}

// seedV10BlockCountParams sets the mainnet v10 values of the parameters the
// v12 upgrade rescales. The v11 upgrade on the v11.x branch keeps them.
func seedV10BlockCountParams(t *testing.T, testApp *app.App, ctx sdk.Context) {
	t.Helper()
	consensusParams, err := testApp.ConsensusKeeper.ParamsStore.Get(ctx)
	require.NoError(t, err)
	consensusParams.Evidence.MaxAgeNumBlocks = 404_400
	require.NoError(t, testApp.ConsensusKeeper.ParamsStore.Set(ctx, consensusParams))

	slashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	slashingParams.SignedBlocksWindow = 10_000
	require.NoError(t, testApp.SlashingKeeper.SetParams(ctx, slashingParams))

	stakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	stakingParams.HistoricalEntries = 10_000
	require.NoError(t, testApp.StakingKeeper.SetParams(ctx, stakingParams))

	fibreParams := testApp.FibreKeeper.GetParams(ctx)
	fibreParams.PaymentPromiseHeightWindow = 1_000
	testApp.FibreKeeper.SetParams(ctx, fibreParams)

	connectionParams := testApp.IBCKeeper.ConnectionKeeper.GetParams(ctx)
	connectionParams.MaxExpectedTimePerBlock = uint64((13 * time.Second).Nanoseconds())
	testApp.IBCKeeper.ConnectionKeeper.SetParams(ctx, connectionParams)
}

// TestV13UpgradePreservesState checks that the v13 upgrade runs module
// migrations and does not repeat the v12 upgrade's state changes: block-count
// parameters governance changed after v12 keep their values.
func TestV13UpgradePreservesState(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	seedNonDefaultBlockCountParams(t, testApp, ctx)

	consensusParams, err := testApp.ConsensusKeeper.ParamsStore.Get(ctx)
	require.NoError(t, err)
	slashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	stakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	fibreParams := testApp.FibreKeeper.GetParams(ctx)
	connectionParams := testApp.IBCKeeper.ConnectionKeeper.GetParams(ctx)
	blobParams := testApp.BlobKeeper.GetParams(ctx)
	moduleVersions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)

	require.NoError(t, testApp.UpgradeKeeper.ApplyUpgrade(ctx, upgradetypes.Plan{
		Name:   "v13",
		Height: ctx.BlockHeight(),
	}))

	gotModuleVersions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.Equal(t, moduleVersions, gotModuleVersions)
	gotConsensusParams, err := testApp.ConsensusKeeper.ParamsStore.Get(ctx)
	require.NoError(t, err)
	require.Equal(t, consensusParams, gotConsensusParams)
	gotSlashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	require.Equal(t, slashingParams, gotSlashingParams)
	gotStakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	require.Equal(t, stakingParams, gotStakingParams)
	require.Equal(t, fibreParams, testApp.FibreKeeper.GetParams(ctx))
	require.Equal(t, connectionParams, testApp.IBCKeeper.ConnectionKeeper.GetParams(ctx))
	require.Equal(t, blobParams, testApp.BlobKeeper.GetParams(ctx))
}

// TestV13UpgradeRemovesSoloMachineClient checks that the v13 upgrade removes
// 06-solomachine from the allowed clients, so an existing solo machine client
// becomes Unauthorized, and keeps 07-tendermint.
func TestV13UpgradeRemovesSoloMachineClient(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	clientKeeper := testApp.IBCKeeper.ClientKeeper
	clientParams := clientKeeper.GetParams(ctx)
	clientParams.AllowedClients = []string{ibcexported.Solomachine, ibcexported.Tendermint}
	clientKeeper.SetParams(ctx, clientParams)

	soloMachine := &solomachine.ClientState{Sequence: 1, ConsensusState: &solomachine.ConsensusState{Diversifier: "d", Timestamp: 1}}
	require.Equal(t, ibcexported.Active, clientKeeper.GetClientStatus(ctx, soloMachine, "06-solomachine-0"))

	require.NoError(t, testApp.UpgradeKeeper.ApplyUpgrade(ctx, upgradetypes.Plan{
		Name:   "v13",
		Height: ctx.BlockHeight(),
	}))

	require.Equal(t, []string{ibcexported.Tendermint}, clientKeeper.GetParams(ctx).AllowedClients)
	require.Equal(t, ibcexported.Unauthorized, clientKeeper.GetClientStatus(ctx, soloMachine, "06-solomachine-0"))
}

// seedNonDefaultBlockCountParams sets the parameters the v12 upgrade rescaled
// to values other than their v12 defaults, as governance could after v12.
func seedNonDefaultBlockCountParams(t *testing.T, testApp *app.App, ctx sdk.Context) {
	t.Helper()
	slashingParams, err := testApp.SlashingKeeper.GetParams(ctx)
	require.NoError(t, err)
	slashingParams.SignedBlocksWindow = 40_000
	require.NoError(t, testApp.SlashingKeeper.SetParams(ctx, slashingParams))

	stakingParams, err := testApp.StakingKeeper.GetParams(ctx)
	require.NoError(t, err)
	stakingParams.HistoricalEntries = 40_000
	require.NoError(t, testApp.StakingKeeper.SetParams(ctx, stakingParams))

	fibreParams := testApp.FibreKeeper.GetParams(ctx)
	fibreParams.PaymentPromiseHeightWindow = 4_000
	testApp.FibreKeeper.SetParams(ctx, fibreParams)

	connectionParams := testApp.IBCKeeper.ConnectionKeeper.GetParams(ctx)
	connectionParams.MaxExpectedTimePerBlock = uint64((5 * time.Second).Nanoseconds())
	testApp.IBCKeeper.ConnectionKeeper.SetParams(ctx, connectionParams)
}

// createValidatorWithCommission creates a validator with specific commission
// rates for testing
func createValidatorWithCommission(t *testing.T, testApp *app.App, ctx sdk.Context, rate string, maxRate string) stakingtypes.Validator {
	rateDec, err := math.LegacyNewDecFromStr(rate)
	require.NoError(t, err)

	maxRateDec, err := math.LegacyNewDecFromStr(maxRate)
	require.NoError(t, err)

	maxChangeRateDec := math.LegacyOneDec()
	require.NoError(t, err)

	validators, err := testApp.StakingKeeper.GetAllValidators(ctx)
	require.NoError(t, err)
	require.Greater(t, len(validators), 0, "Should have at least one validator")

	validator := validators[0]
	validator.Commission = stakingtypes.NewCommission(rateDec, maxRateDec, maxChangeRateDec)

	err = testApp.StakingKeeper.SetValidator(ctx, validator)
	require.NoError(t, err)

	return validator
}

func TestMaxCommissionRate(t *testing.T) {
	t.Run("editing validator commission to 55% should succeed", func(t *testing.T) {
		consensusParams := app.DefaultConsensusParams()
		testApp, _, _ := util.NewTestAppWithGenesisSet(consensusParams)

		// Set the block time to 25 hours ahead of the genesis block to ensure
		// the commission rate can be updated.
		ctx := testApp.NewContext(false).WithBlockTime(util.GenesisTime.Add(time.Hour * 25))

		validator := createValidatorWithCommission(t, testApp, ctx, "0.20", "1.00")
		valAddr, err := sdk.ValAddressFromBech32(validator.GetOperator())
		require.NoError(t, err)

		msgServer := stakingkeeper.NewMsgServerImpl(testApp.StakingKeeper)
		newRate := math.LegacyNewDecWithPrec(55, 2) // 55%
		description := stakingtypes.NewDescription("moniker", "identity", "website", "securityContact", "details")
		msg := stakingtypes.NewMsgEditValidator(
			valAddr.String(),
			description,
			&newRate,
			nil,
		)

		_, err = msgServer.EditValidator(ctx, msg)
		require.NoError(t, err)

		// Verify the commission rate was updated
		updatedValidator, err := testApp.StakingKeeper.GetValidator(ctx, valAddr)
		require.NoError(t, err)
		require.Equal(t, newRate, updatedValidator.Commission.Rate)
	})

	t.Run("editing validator commission to 65% should fail", func(t *testing.T) {
		consensusParams := app.DefaultConsensusParams()
		testApp, _, _ := util.NewTestAppWithGenesisSet(consensusParams)

		// Set the block time to 25 hours ahead of the genesis block to ensure
		// the commission rate can be updated.
		ctx := testApp.NewContext(false).WithBlockTime(util.GenesisTime.Add(time.Hour * 25))

		// Set up validator with a high max change rate to allow commission changes
		validator := createValidatorWithCommission(t, testApp, ctx, "0.20", "1.00")
		valAddr, err := sdk.ValAddressFromBech32(validator.GetOperator())
		require.NoError(t, err)

		msgServer := stakingkeeper.NewMsgServerImpl(testApp.StakingKeeper)
		newRate := math.LegacyNewDecWithPrec(65, 2) // 65%
		description := stakingtypes.NewDescription("moniker", "identity", "website", "securityContact", "details")
		msg := stakingtypes.NewMsgEditValidator(
			valAddr.String(),
			description,
			&newRate,
			nil,
		)

		_, err = msgServer.EditValidator(ctx, msg)
		require.Error(t, err)
		require.Contains(t, err.Error(), "commission rate cannot be greater than the max commission rate")
	})
}
