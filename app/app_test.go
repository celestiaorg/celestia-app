package app_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/testnode"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	minfeetypes "github.com/celestiaorg/celestia-app/v13/x/minfee/types"
	abci "github.com/cometbft/cometbft/abci/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	tmdb "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew(t *testing.T) {
	logger := log.NewNopLogger()
	db := tmdb.NewMemDB()
	traceStore := &NoopWriter{}
	delayedPrecommitTimeout := time.Second
	appOptions := NoopAppOptions{}

	got := app.New(logger, db, traceStore, delayedPrecommitTimeout, 0, appOptions)

	t.Run("initializes ICAHostKeeper", func(t *testing.T) {
		assert.NotNil(t, got.ICAHostKeeper)
	})
	t.Run("initializes ScopedICAHostKeeper", func(t *testing.T) {
		assert.NotNil(t, got.ScopedICAHostKeeper)
	})
	t.Run("initializes StakingKeeper", func(t *testing.T) {
		assert.NotNil(t, got.StakingKeeper)
	})
	t.Run("should have set StakingKeeper hooks", func(t *testing.T) {
		// StakingKeeper doesn't expose a GetHooks method so this checks if
		// hooks have been set by verifying the subsequent call to SetHooks
		// will panic.
		assert.Panics(t, func() { got.StakingKeeper.SetHooks(nil) })
	})
	t.Run("should have set the minfee key table", func(t *testing.T) {
		subspace := got.GetSubspace(minfeetypes.ModuleName)
		hasKeyTable := subspace.HasKeyTable()
		assert.True(t, hasKeyTable)
	})
}

func TestInitChain(t *testing.T) {
	logger := log.NewNopLogger()
	db := tmdb.NewMemDB()
	traceStore := &NoopWriter{}
	delayedPrecommitTimeout := time.Second
	appOptions := NoopAppOptions{}
	testApp := app.New(logger, db, traceStore, delayedPrecommitTimeout, 0, appOptions, baseapp.SetChainID(testfactory.ChainID))
	genesisState, _, _ := util.GenesisStateWithSingleValidator(testApp, "account")
	appStateBytes, err := json.MarshalIndent(genesisState, "", " ")
	require.NoError(t, err)
	genesis := testnode.DefaultConfig().Genesis.WithChainID(testApp.ChainID())

	type testCase struct {
		name      string
		request   abci.RequestInitChain
		wantPanic bool
	}
	testCases := []testCase{
		{
			name: "should not panic on a genesis that does not contain an app version",
			request: abci.RequestInitChain{
				Time:    genesis.GenesisTime,
				ChainId: genesis.ChainID,
				ConsensusParams: &tmproto.ConsensusParams{
					Block:     &tmproto.BlockParams{},
					Evidence:  genesis.ConsensusParams.Evidence,
					Validator: genesis.ConsensusParams.Validator,
					Version:   &tmproto.VersionParams{}, // explicitly set to empty to remove app version.
				},
				AppStateBytes: appStateBytes,
				InitialHeight: 0,
			},
			wantPanic: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			application := app.New(logger, db, traceStore, delayedPrecommitTimeout, 0, appOptions, baseapp.SetChainID(testfactory.ChainID))
			if tc.wantPanic {
				_, err := application.InitChain(&tc.request)
				assert.Error(t, err)
			} else {
				_, err := application.InitChain(&tc.request)
				assert.NoError(t, err)
			}
		})
	}
}

func TestModuleAccountAddrs(t *testing.T) {
	t.Run("should contain all the module account addresses", func(t *testing.T) {
		testApp := getTestApp()
		got := testApp.ModuleAccountAddrs()

		want := map[string]bool{
			"celestia10d07y265gmmuvt4z0w9aw880jnsr700jtgz4v7": true,
			"celestia13d6j8m8tmeaz0t92a04azv5efmr8gxygtngtm9": true,
			"celestia17xpfvakm2amg962yls6f84z3kell8c5lpnjs3s": true,
			"celestia1fl48vsnmsdzcv85q5d2q4z5ajdha8yu3y3clr6": true,
			"celestia1jv65s3grqf6v6jl3dp4t6c9t9rk99cd8k44vnj": true,
			"celestia1m20fddqpmfuwcz2r9ckj6wd70p5e75t8y22wqj": true,
			"celestia1m3h30wlvsf8llruxtpukdvsy0km2kum8emkgad": true,
			"celestia1mqcszwafr476x3rud8qyufdegn7gvxh99rc2gk": true,
			"celestia1tygms3xhhs3yv487phx3dw4a95jn7t7ls3yw4w": true,
			"celestia1vlthgax23ca9syk7xgaz347xmf4nunefkz88ka": true,
			"celestia1yl6hdjhmkf37639730gffanpzndzdpmhl48edw": true,
		}
		want[authtypes.NewModuleAddress("fibre").String()] = true
		want[authtypes.NewModuleAddress("key_rotation_fee_pool").String()] = true
		assert.Equal(t, want, got)
	})
	t.Run("should be able to rederive the module account addresses from the module names", func(t *testing.T) {
		testApp := getTestApp()
		got := testApp.ModuleAccountAddrs()

		moduleNames := []string{
			"fee_collector",
			"distribution",
			"gov",
			"mint",
			"bonded_tokens_pool",
			"not_bonded_tokens_pool",
			"transfer",
			"interchainaccounts",
			"hyperlane",
			"warp",
			"forwarding",
			"fibre",
			"key_rotation_fee_pool",
		}
		for _, moduleName := range moduleNames {
			address := authtypes.NewModuleAddress(moduleName).String()
			assert.Contains(t, got, address)
		}
		assert.Equal(t, len(moduleNames), len(got))
	})
}

func TestBlockedAddresses(t *testing.T) {
	testApp := getTestApp()
	got := testApp.BlockedAddresses()

	t.Run("blocked addresses should not contain the gov module address", func(t *testing.T) {
		govAddress := authtypes.NewModuleAddress(govtypes.ModuleName).String()
		assert.NotContains(t, got, govAddress)
	})
	t.Run("blocked addresses should contain all the other module addresses", func(t *testing.T) {
		moduleNames := []string{
			"fee_collector",
			"distribution",
			"mint",
			"bonded_tokens_pool",
			"not_bonded_tokens_pool",
			"transfer",
			"interchainaccounts",
			"hyperlane",
			"warp",
			"forwarding",
			"fibre",
			"key_rotation_fee_pool",
		}
		for _, moduleName := range moduleNames {
			address := authtypes.NewModuleAddress(moduleName).String()
			assert.Contains(t, got, address)
		}
		assert.Equal(t, len(moduleNames), len(got))
	})
}

func TestNodeHome(t *testing.T) {
	// Test that NodeHome is accessible and non-empty
	assert.NotEmpty(t, app.NodeHome, "NodeHome should be set and non-empty")

	// Test that NodeHome contains the expected directory name
	assert.Contains(t, app.NodeHome, ".celestia-app", "NodeHome should contain .celestia-app directory")
}

// NoopWriter is a no-op implementation of a writer.
type NoopWriter struct{}

func (nw *NoopWriter) Write(p []byte) (n int, err error) {
	return len(p), nil
}

// NoopAppOptions is a no-op implementation of servertypes.AppOptions.
type NoopAppOptions struct{}

func (nao NoopAppOptions) Get(string) any {
	return nil
}

func getTestApp() *app.App {
	logger := log.NewNopLogger()
	db := tmdb.NewMemDB()
	traceStore := &NoopWriter{}
	delayedPrecommitTimeout := time.Second
	appOptions := NoopAppOptions{}
	return app.New(logger, db, traceStore, delayedPrecommitTimeout, 0, appOptions)
}

// TestInitChainMigratesLegacyFibreGenesis imports fibre state as v10 exports it.
// InitChainer records the v11 module versions, so InitGenesis must apply the
// fibre 1-to-2 migration itself.
func TestInitChainMigratesLegacyFibreGenesis(t *testing.T) {
	logger := log.NewNopLogger()
	db := tmdb.NewMemDB()
	testApp := app.New(logger, db, &NoopWriter{}, time.Second, 0, NoopAppOptions{}, baseapp.SetChainID(testfactory.ChainID))
	genesisState, _, _ := util.GenesisStateWithSingleValidator(testApp, "account")
	cdc := testApp.AppCodec()

	lower := sdk.AccAddress([]byte("genesis_signer______")).String()
	upper := strings.ToUpper(lower)
	other := sdk.AccAddress([]byte("genesis_other_signer")).String()
	escrowed := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 500), sdk.NewInt64Coin("stake", 70))

	fibreGenesis := fibretypes.DefaultGenesis()
	fibreGenesis.EscrowAccounts = []fibretypes.EscrowAccount{
		{Signer: upper, Balance: sdk.NewInt64Coin(appconsts.BondDenom, 500), AvailableBalance: sdk.NewInt64Coin(appconsts.BondDenom, 500)},
		{Signer: other, Balance: sdk.NewInt64Coin("stake", 70), AvailableBalance: sdk.NewInt64Coin("stake", 70)},
	}
	genesisState[fibretypes.ModuleName] = cdc.MustMarshalJSON(fibreGenesis)

	var bankGenesis banktypes.GenesisState
	cdc.MustUnmarshalJSON(genesisState[banktypes.ModuleName], &bankGenesis)
	bankGenesis.Balances = append(bankGenesis.Balances, banktypes.Balance{
		Address: authtypes.NewModuleAddress(fibretypes.ModuleName).String(),
		Coins:   escrowed,
	})
	if !bankGenesis.Supply.IsZero() {
		bankGenesis.Supply = bankGenesis.Supply.Add(escrowed...)
	}
	genesisState[banktypes.ModuleName] = cdc.MustMarshalJSON(&bankGenesis)

	appStateBytes, err := json.MarshalIndent(genesisState, "", " ")
	require.NoError(t, err)
	genesis := testnode.DefaultConfig().Genesis.WithChainID(testApp.ChainID())
	_, err = testApp.InitChain(&abci.RequestInitChain{
		Time:            genesis.GenesisTime,
		ChainId:         genesis.ChainID,
		ConsensusParams: genesis.ConsensusParams,
		AppStateBytes:   appStateBytes,
	})
	require.NoError(t, err)

	ctx := testApp.NewContext(false)
	account, found := testApp.FibreKeeper.GetEscrowAccount(ctx, lower)
	require.True(t, found, "the uppercase escrow is stored under its canonical signer")
	require.Equal(t, sdk.NewInt64Coin(appconsts.BondDenom, 500), account.Balance)
	_, found = testApp.FibreKeeper.GetEscrowAccount(ctx, other)
	require.False(t, found, "the non-utia escrow is refunded")
	otherAddr, err := sdk.AccAddressFromBech32(other)
	require.NoError(t, err)
	require.Equal(t, sdk.NewInt64Coin("stake", 70), testApp.BankKeeper.GetBalance(ctx, otherAddr, "stake"))
}

// TestQueryRejectsPinnedValidatePaymentPromise checks that an ABCI query for
// ValidatePaymentPromise at a set height is refused before it reaches the keeper.
func TestQueryRejectsPinnedValidatePaymentPromise(t *testing.T) {
	testApp, _ := util.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams())
	const path = "/celestia.fibre.v1.Query/ValidatePaymentPromise"
	const rejected = "query height is not supported"
	data, err := (&fibretypes.QueryValidatePaymentPromiseRequest{}).Marshal()
	require.NoError(t, err)

	pinned, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: path, Data: data, Height: testApp.LastBlockHeight()})
	require.NoError(t, err)
	require.Equal(t, sdkerrors.ErrInvalidRequest.ABCICode(), pinned.Code)
	require.Contains(t, pinned.Log, rejected)

	// Without a height the query reaches the keeper, which rejects the empty promise.
	unpinned, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: path, Data: data})
	require.NoError(t, err)
	require.NotZero(t, unpinned.Code)
	require.NotContains(t, unpinned.Log, rejected)
}
