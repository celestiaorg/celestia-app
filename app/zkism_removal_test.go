package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/store/metrics"
	"cosmossdk.io/store/rootmulti"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	tmdb "github.com/cosmos/cosmos-db"
	"github.com/stretchr/testify/require"
)

// zkismStoreKey is the store name that x/zkism used up to app version 12.
const zkismStoreKey = "zkism"

// TestV13UpgradeDeletesZkismStore opens a pre-v13 node's database, which has a
// zkism store, with the v13 upgrade info that the old binary wrote. The v13 app
// must load and delete the zkism store and its data.
func TestV13UpgradeDeletesZkismStore(t *testing.T) {
	home := setNodeHome(t)
	db := tmdb.NewMemDB()

	keys := getTestApp().CommitMultiStore().(*rootmulti.Store).StoreKeysByName()
	oldStore := rootmulti.NewStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	for _, key := range keys {
		switch key.(type) {
		case *storetypes.KVStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeIAVL, nil)
		case *storetypes.TransientStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeTransient, nil)
		case *storetypes.MemoryStoreKey:
			oldStore.MountStoreWithDB(key, storetypes.StoreTypeMemory, nil)
		}
	}
	zkismKey, ok := keys[zkismStoreKey]
	if !ok {
		zkismKey = storetypes.NewKVStoreKey(zkismStoreKey)
		oldStore.MountStoreWithDB(zkismKey, storetypes.StoreTypeIAVL, nil)
	}
	require.NoError(t, oldStore.LoadLatestVersion())
	oldStore.GetKVStore(zkismKey).Set([]byte("ism"), []byte("state"))
	oldStore.Commit()
	require.True(t, hasStoreData(t, db, zkismStoreKey))

	writeUpgradeInfo(t, home, []byte(`{"name":"v13","height":2}`))

	var v13App *app.App
	require.NotPanics(t, func() {
		v13App = app.New(log.NewNopLogger(), db, &NoopWriter{}, time.Second, 0, NoopAppOptions{})
	})
	require.EqualValues(t, 1, v13App.LastBlockHeight())
	require.NotContains(t, v13App.CommitMultiStore().(*rootmulti.Store).StoreKeysByName(), zkismStoreKey)
	require.False(t, hasStoreData(t, db, zkismStoreKey))
}

// hasStoreData reports whether db holds any key of the IAVL store name.
func hasStoreData(t *testing.T, db tmdb.DB, name string) bool {
	t.Helper()
	prefix := []byte("s/k:" + name + "/")
	it, err := db.Iterator(prefix, storetypes.PrefixEndBytes(prefix))
	require.NoError(t, err)
	defer it.Close()
	return it.Valid()
}
