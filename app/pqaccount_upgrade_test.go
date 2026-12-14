package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/test/util"
	pqaccounttypes "github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	tmdb "github.com/cosmos/cosmos-db"
	"github.com/stretchr/testify/require"
)

// TestV13UpgradeAddsPqAccountStore opens a v12 node's database, which has no
// pqaccount store, with the v13 upgrade info that the v12 binary wrote. The
// v13 app must add the store instead of failing to load.
func TestV13UpgradeAddsPqAccountStore(t *testing.T) {
	home := setNodeHome(t)
	db := tmdb.NewMemDB()

	keys := getTestApp().CommitMultiStore().(*rootmulti.Store).StoreKeysByName()
	v12Store := rootmulti.NewStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	for name, key := range keys {
		if name == pqaccounttypes.StoreKey {
			continue
		}
		switch key.(type) {
		case *storetypes.KVStoreKey:
			v12Store.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
		case *storetypes.TransientStoreKey:
			v12Store.MountStoreWithDB(key, storetypes.StoreTypeTransient, nil)
		case *storetypes.MemoryStoreKey:
			v12Store.MountStoreWithDB(key, storetypes.StoreTypeMemory, nil)
		}
	}
	require.NoError(t, v12Store.LoadLatestVersion())
	v12Store.Commit()

	writeUpgradeInfo(t, home, []byte(`{"name":"v13","height":2}`))

	var v13App *app.App
	require.NotPanics(t, func() {
		v13App = app.New(log.NewNopLogger(), db, &NoopWriter{}, time.Second, 0, NoopAppOptions{})
	})
	require.EqualValues(t, 1, v13App.LastBlockHeight())
	require.NotNil(t, v13App.CommitMultiStore().GetCommitKVStore(v13App.GetKey(pqaccounttypes.StoreKey)))
}

// TestV13UpgradeInitializesPqAccount checks that the v13 upgrade gives a chain
// without x/pqaccount the module at consensus version 1, with ML-DSA-65 keys
// disabled.
func TestV13UpgradeInitializesPqAccount(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	upgradeStore := ctx.KVStore(testApp.GetKey(upgradetypes.StoreKey))
	upgradeStore.Delete(append([]byte{upgradetypes.VersionMapByte}, pqaccounttypes.ModuleName...))
	pqStore := ctx.KVStore(testApp.GetKey(pqaccounttypes.StoreKey))
	pqStore.Delete(pqaccounttypes.ParamsKey)
	versions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.NotContains(t, versions, pqaccounttypes.ModuleName)

	require.NoError(t, testApp.UpgradeKeeper.ApplyUpgrade(ctx, upgradetypes.Plan{Name: "v13", Height: ctx.BlockHeight()}))

	versions, err = testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, versions[pqaccounttypes.ModuleName])
	// GetParams falls back to the defaults, so check that the upgrade wrote them.
	require.True(t, pqStore.Has(pqaccounttypes.ParamsKey))
	require.False(t, testApp.PqAccountKeeper.IsMlDsa65Enabled(ctx))
}

// TestV13UpgradeKeepsExistingPqAccountStore opens a database that already has
// the pqaccount store, with v13 upgrade info for the next height. The app must
// load it and keep its data.
func TestV13UpgradeKeepsExistingPqAccountStore(t *testing.T) {
	home := setNodeHome(t)
	db := tmdb.NewMemDB()

	keys := getTestApp().CommitMultiStore().(*rootmulti.Store).StoreKeysByName()
	store := rootmulti.NewStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	for _, key := range keys {
		switch key.(type) {
		case *storetypes.KVStoreKey:
			store.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
		case *storetypes.TransientStoreKey:
			store.MountStoreWithDB(key, storetypes.StoreTypeTransient, nil)
		case *storetypes.MemoryStoreKey:
			store.MountStoreWithDB(key, storetypes.StoreTypeMemory, nil)
		}
	}
	require.NoError(t, store.LoadLatestVersion())
	store.GetCommitKVStore(keys[pqaccounttypes.StoreKey]).Set([]byte("k"), []byte("v"))
	store.Commit()

	writeUpgradeInfo(t, home, []byte(`{"name":"v13","height":2}`))

	var v13App *app.App
	require.NotPanics(t, func() {
		v13App = app.New(log.NewNopLogger(), db, &NoopWriter{}, time.Second, 0, NoopAppOptions{})
	})
	require.EqualValues(t, 1, v13App.LastBlockHeight())
	pq := v13App.CommitMultiStore().GetCommitKVStore(v13App.GetKey(pqaccounttypes.StoreKey))
	require.Equal(t, []byte("v"), pq.Get([]byte("k")))
	commit := v13App.CommitMultiStore().Commit()
	require.EqualValues(t, 2, commit.Version)
}
