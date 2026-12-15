package fibre

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
<<<<<<< HEAD
	"github.com/aws/smithy-go"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
=======
>>>>>>> 2942b13 (fix(fibre): [medium] index object shards before the PUT so cancelled uploads are pruned (#8922))
	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
	"github.com/cockroachdb/pebble/v2/vfs/errorfs"
	"github.com/stretchr/testify/require"
)

// TestStorePutCommitFailureCleanup verifies that a local payload is removed
// when its metadata commit fails, unless a marker may still reference it.
func TestStorePutCommitFailureCleanup(t *testing.T) {
	for _, markerState := range []string{"missing", "present", "read error"} {
		t.Run(markerState, func(t *testing.T) {
			store := newMarkerTestStore(t)
			local := storeLocalBackend(t, store)
			promise, hash := packedTestPromise(t)
			if markerState != "missing" {
				require.NoError(t, store.db.Set(shardKey(promise.Commitment, hash), encodeShardMarkerForBackend(localBackendTag, 1), pebbledb.NoSync))
				require.NoError(t, store.db.Flush())
			}
			failReads := reopenReadOnly(t, store, local.fs)
			failReads.Store(markerState == "read error")
			defer failReads.Store(false)
			err := store.Put(t.Context(), promise, packedTestShard(1), promise.CreationTimestamp)
			require.ErrorIs(t, err, pebbledb.ErrReadOnly)
			require.ErrorContains(t, err, "committing metadata")
			has, err := local.Has(t.Context(), promise.Commitment, hash)
			require.NoError(t, err)
			require.Equal(t, markerState != "missing", has)
			if markerState == "read error" {
				_, _, err := store.db.Get(shardKey(promise.Commitment, hash))
				require.ErrorIs(t, err, errorfs.ErrInjected)
			}
		})
	}
}

// TestStorePutObjectCommitFailure verifies that object storage commits the
// metadata before the PUT, so a failed commit sends nothing to the bucket.
func TestStorePutObjectCommitFailure(t *testing.T) {
	store := newMarkerTestStore(t)
	promise, _ := packedTestPromise(t)
	reopenReadOnly(t, store, storeLocalBackend(t, store).fs)
	puts := 0
	client := &s3ObjectClientStub{
		putObject: func(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
			puts++
			return &s3.PutObjectOutput{}, nil
		},
	}
	store.shards = newRoutedStorage(newObjectBackend(client, objectNamespace{Bucket: "bucket"}), nil)
	err := store.Put(t.Context(), promise, packedTestShard(1), time.Now().Add(time.Hour))
	require.ErrorIs(t, err, pebbledb.ErrReadOnly)
	require.ErrorContains(t, err, "committing metadata")
	require.Zero(t, puts)
}

// TestStorePutObjectDeadline verifies that the object PUT must end one margin
// before the shard's prune time, so it can no longer land once the pruner may
// delete its key.
func TestStorePutObjectDeadline(t *testing.T) {
	store := newMarkerTestStore(t)
	promise, _ := packedTestPromise(t)
	pruneAt := time.Now().Add(objectPutPruneMargin + 10*time.Second)
	var deadline time.Time
	client := &s3ObjectClientStub{
		putObject: func(ctx context.Context, _ *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
			deadline, _ = ctx.Deadline()
			return &s3.PutObjectOutput{}, nil
		},
	}
	store.shards = newRoutedStorage(newObjectBackend(client, objectNamespace{Bucket: "bucket"}), nil)
	require.NoError(t, store.Put(t.Context(), promise, packedTestShard(1), pruneAt))
	require.True(t, deadline.Equal(pruneAt.Add(-objectPutPruneMargin)), "PUT deadline %v", deadline)
}

// reopenReadOnly reopens the store's database read-only, so every metadata
// commit fails, and returns a switch that makes its file reads fail.
func reopenReadOnly(t *testing.T, store *Store, filesystem vfs.FS) *atomic.Bool {
	t.Helper()
	require.NoError(t, store.db.Close())
	var failReads atomic.Bool
	filesystem = errorfs.Wrap(filesystem, errorfs.InjectorFunc(func(op errorfs.Op) error {
		if failReads.Load() && op.Kind == errorfs.OpFileReadAt {
			return errorfs.ErrInjected
		}
		return nil
	}))
	var err error
	store.db, err = pebbledb.Open(memStorePath, &pebbledb.Options{FS: filesystem, ReadOnly: true})
	require.NoError(t, err)
	return &failReads
}
