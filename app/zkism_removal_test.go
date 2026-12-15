package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/store/iavl"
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

// zkismStoreKey is the store name that x/zkism used up to app version 12.
const zkismStoreKey = "zkism"

// TestV13UpgradeDeletesZkismStore opens a pre-v13 node's database, which has a
// zkism store and no pqaccount store, with the v13 upgrade info that the old
// binary wrote. The v13 app must load, delete the zkism store and its data, and
// add the pqaccount store in the same load.
func TestV13UpgradeDeletesZkismStore(t *testing.T) {
	home := setNodeHome(t)
	db := tmdb.NewMemDB()

	keys := getTestApp().CommitMultiStore().(*rootmulti.Store).StoreKeysByName()
	oldStore := rootmulti.NewStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	for name, key := range keys {
		if name == pqaccounttypes.StoreKey {
			continue
		}
		switch key.(type) {
		case *storetypes.KVStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
		case *storetypes.TransientStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeTransient, nil)
		case *storetypes.MemoryStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeMemory, nil)
		}
	}
	zkismKey := storetypes.NewKVStoreKey(zkismStoreKey)
	oldStore.MountStoreWithDB(zkismKey, storetypes.StoreTypeIAVL, nil)
	require.NoError(t, oldStore.LoadLatestVersion())
	oldStore.GetKVStore(zkismKey).Set([]byte("ism"), []byte("state"))
	oldStore.Commit()
	require.Equal(t, 1, zkismStoreSize(t, db, 1))

	writeUpgradeInfo(t, home, []byte(`{"name":"v13","height":2}`))

	var v13App *app.App
	require.NotPanics(t, func() {
		v13App = app.New(log.NewNopLogger(), db, &NoopWriter{}, time.Second, 0, NoopAppOptions{})
	})
	require.EqualValues(t, 1, v13App.LastBlockHeight())
	require.NotNil(t, v13App.CommitMultiStore().GetCommitKVStore(v13App.GetKey(pqaccounttypes.StoreKey)))

	// The upgrade block's commit drops the store.
	ms := v13App.CommitMultiStore().(*rootmulti.Store)
	ms.Commit()
	require.NotContains(t, ms.StoreKeysByName(), zkismStoreKey)
	info, err := ms.GetCommitInfo(2)
	require.NoError(t, err)
	for _, store := range info.StoreInfos {
		require.NotEqual(t, zkismStoreKey, store.Name)
	}
	// IAVL keeps version 1 until pruning; version 2 of the tree must be empty.
	require.Zero(t, zkismStoreSize(t, db, 2))

	// A restart after the upgrade loads without the store.
	require.NotPanics(t, func() {
		v13App = app.New(log.NewNopLogger(), db, &NoopWriter{}, time.Second, 0, NoopAppOptions{})
	})
	require.EqualValues(t, 2, v13App.LastBlockHeight())
}

// zkismStoreSize returns the number of keys in the zkism IAVL store at version.
func zkismStoreSize(t *testing.T, db tmdb.DB, version int64) int {
	t.Helper()
	store, err := iavl.LoadStore(tmdb.NewPrefixDB(db, []byte("s/k:"+zkismStoreKey+"/")), log.NewNopLogger(),
		storetypes.NewKVStoreKey(zkismStoreKey), storetypes.CommitID{Version: version}, 0, false, metrics.NewNoOpMetrics())
	require.NoError(t, err)
	it := store.Iterator(nil, nil)
	defer it.Close()
	n := 0
	for ; it.Valid(); it.Next() {
		n++
	}
	return n
}

// TestV13UpgradeDropsZkismModuleVersion checks that the v13 upgrade removes
// zkism from the x/upgrade module version map, where a pre-v13 chain has it.
func TestV13UpgradeDropsZkismModuleVersion(t *testing.T) {
	testApp, _, _ := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)
	versionKey := append([]byte{upgradetypes.VersionMapByte}, zkismStoreKey...)
	ctx.KVStore(testApp.GetKey(upgradetypes.StoreKey)).Set(versionKey, []byte{0, 0, 0, 0, 0, 0, 0, 1})
	versions, err := testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 1, versions[zkismStoreKey])

	require.NoError(t, testApp.UpgradeKeeper.ApplyUpgrade(ctx, upgradetypes.Plan{Name: "v13", Height: ctx.BlockHeight()}))

	versions, err = testApp.UpgradeKeeper.GetModuleVersionMap(ctx)
	require.NoError(t, err)
	require.NotContains(t, versions, zkismStoreKey)
}
