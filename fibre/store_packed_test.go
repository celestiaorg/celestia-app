package fibre

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
)

// fakeS3 is an in-memory object store that honours range GETs so packed shard
// round-trips can be exercised without a live S3.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    int
	deletes int // DELETE requests, not keys
	// deleteErr fails every DeleteObject request.
	deleteErr error
}

func newFakeS3() *fakeS3 { return &fakeS3{objects: map[string][]byte{}} }

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	body, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts++
	f.objects[aws.ToString(in.Key)] = body
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "NoSuchKey"}
	}
	if r := aws.ToString(in.Range); r != "" {
		start, end := parseByteRange(r)
		data = data[start : end+1]
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func (f *fakeS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.objects[aws.ToString(in.Key)]; !ok {
		return nil, &smithy.GenericAPIError{Code: "NotFound"}
	}
	return &s3.HeadObjectOutput{}, nil
}

func (f *fakeS3) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes++
	if f.deleteErr != nil {
		return nil, f.deleteErr
	}
	delete(f.objects, aws.ToString(in.Key))
	return &s3.DeleteObjectOutput{}, nil
}

func (f *fakeS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes++
	for _, obj := range in.Delete.Objects {
		delete(f.objects, aws.ToString(obj.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (f *fakeS3) count() (puts, deletes, objects int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.puts, f.deletes, len(f.objects)
}

func parseByteRange(r string) (int64, int64) {
	spec := strings.TrimPrefix(r, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	start, _ := strconv.ParseInt(parts[0], 10, 64)
	end, _ := strconv.ParseInt(parts[1], 10, 64)
	return start, end
}

// newPackedStore wires an in-memory object store with a packed backend over a
// memory store's Pebble database.
func newPackedStore(t *testing.T, shardsPerObject int) (*Store, *fakeS3) {
	t.Helper()
	store := newMarkerTestStore(t)
	fake := newFakeS3()
	object := newObjectBackend(fake, objectNamespace{Bucket: "bucket", Prefix: "fibre", ChainID: "chain", ValidatorAddress: "validator"})
	metrics, err := newServerMetrics(noop.NewMeterProvider().Meter("packed-test"), newOccupancy(unlimitedBudget))
	require.NoError(t, err)
	object.metrics = metrics
	store.shards = newRoutedStorage(object, store.shards.primary)
	store.shards.packed = newTestPackedBackend(object, store.db, shardsPerObject)
	return store, fake
}

// newTestPackedBackend shortens the flush delay so partial batches upload fast.
func newTestPackedBackend(object *objectBackend, db *pebbledb.DB, shardsPerObject int) *packedBackend {
	packed := newPackedBackend(object, db, shardsPerObject)
	packed.flushDelay = 50 * time.Millisecond
	return packed
}

func packedTestPromise(t *testing.T) (*PaymentPromise, []byte) {
	t.Helper()
	promise := &PaymentPromise{
		ChainID:           "test-chain",
		SignerKey:         secp256k1.GenPrivKey().PubKey().(*secp256k1.PubKey),
		Commitment:        generateCommitment(),
		CreationTimestamp: time.Unix(1, 0),
		Signature:         []byte{1},
	}
	hash, err := promise.Hash()
	require.NoError(t, err)
	return promise, hash
}

func packedTestShard(n int) *types.BlobShard {
	rows := make([]*types.BlobRow, n)
	for i := range rows {
		rows[i] = &types.BlobRow{Index: uint32(i), Data: bytes.Repeat([]byte{byte(i + 1)}, 64)}
	}
	return &types.BlobShard{Rlcs: []byte("rlc"), Rows: rows}
}

// putConcurrently stores every (promise, shard) pair concurrently so a batch of
// shardsPerObject fills from count-based flush, not just the timer.
func putConcurrently(t *testing.T, store *Store, promises []*PaymentPromise, shard *types.BlobShard) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make([]error, len(promises))
	for i, promise := range promises {
		wg.Go(func() {
			errs[i] = store.Put(t.Context(), promise, shard, promise.CreationTimestamp)
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
}

func TestPackedMarkerRoundTrip(t *testing.T) {
	var packID [packIDSize]byte
	copy(packID[:], bytes.Repeat([]byte{0xab}, packIDSize))
	marker := encodePackedShardMarker(4096, 1<<20, packID)

	tag, size, err := decodeShardMarkerBackend(marker)
	require.NoError(t, err)
	require.Equal(t, packedObjectBackendTag, tag)
	require.Equal(t, int64(4096), size)

	gotID, offset, gotSize, err := decodePackedShardMarker(marker)
	require.NoError(t, err)
	require.Equal(t, packID, gotID)
	require.Equal(t, int64(1<<20), offset)
	require.Equal(t, int64(4096), gotSize)

	// A plain object marker is not decodable as packed.
	_, _, _, err = decodePackedShardMarker(encodeShardMarkerForBackend(objectBackendTag, 10))
	require.ErrorIs(t, err, ErrStoreIntegrity)
}

// TestPackingDisabledNoBackend proves that with shards_per_object = 1 no packed
// backend is attached and the plain one-object-per-shard path is unchanged.
func TestPackingDisabledNoBackend(t *testing.T) {
	require.Nil(t, newMarkerTestStore(t).shards.packed)
}

// TestPackedFullBatchOnePutRangeReadAndPrune is the core lifecycle: N shards
// become one PUT, each round-trips via a ranged GET, and the object is deleted
// only once its last member is pruned.
func TestPackedFullBatchOnePutRangeReadAndPrune(t *testing.T) {
	const n = 4
	store, fake := newPackedStore(t, n)
	shard := packedTestShard(3)

	promises := make([]*PaymentPromise, n)
	hashes := make([][]byte, n)
	for i := range promises {
		promises[i], hashes[i] = packedTestPromise(t)
	}
	putConcurrently(t, store, promises, shard)

	puts, _, objects := fake.count()
	require.Equal(t, 1, puts, "the whole batch is a single PUT")
	require.Equal(t, 1, objects)

	// Every shard reads back through a ranged GET of the shared object.
	for i, promise := range promises {
		got, err := store.Get(t.Context(), promise.Commitment)
		require.NoError(t, err)
		require.Equal(t, shard, got)
		has, err := store.Has(t.Context(), promise.Commitment, hashes[i])
		require.NoError(t, err)
		require.True(t, has)
	}

	size, err := store.Size(t.Context())
	require.NoError(t, err)
	require.Equal(t, int64(n)*shardBinarySize(shard), size)

	// Prune everything before a far-future time: all members expire together.
	pruned, freed, err := store.PruneBefore(t.Context(), time.Unix(100, 0))
	require.NoError(t, err)
	require.Equal(t, n, pruned)
	require.Equal(t, int64(n)*shardBinarySize(shard), freed)

	_, deletes, objects := fake.count()
	require.Equal(t, 1, deletes, "the object is deleted exactly once")
	require.Zero(t, objects)
	size, err = store.Size(t.Context())
	require.NoError(t, err)
	require.Zero(t, size)
}

// TestPackedObjectRetainedUntilLastShardExpires checks delete granularity: a
// packed object survives while any member is still live, and so do the markers
// and the occupancy of the members that have expired.
func TestPackedObjectRetainedUntilLastShardExpires(t *testing.T) {
	const n = 3
	store, fake := newPackedStore(t, n)
	shard := packedTestShard(2)

	promises := make([]*PaymentPromise, n)
	for i := range promises {
		promises[i], _ = packedTestPromise(t)
	}
	// Stagger prune times by a whole minute (the prune index is minute-precision)
	// so members expire in separate passes, within maxPackedPruneSpread so they
	// still share one object.
	pruneAts := []time.Time{time.Unix(60, 0), time.Unix(60, 0), time.Unix(120, 0)}
	var wg sync.WaitGroup
	for i, promise := range promises {
		wg.Go(func() {
			require.NoError(t, store.Put(t.Context(), promise, shard, pruneAts[i]))
		})
	}
	wg.Wait()
	_, _, objects := fake.count()
	require.Equal(t, 1, objects)

	// The first two members expire; the object must remain for the third.
	pruned, freed, err := store.PruneBefore(t.Context(), time.Unix(120, 0))
	require.NoError(t, err)
	require.Zero(t, pruned)
	require.Zero(t, freed)
	_, deletes, objects := fake.count()
	require.Zero(t, deletes)
	require.Equal(t, 1, objects)
	got, err := store.Get(t.Context(), promises[2].Commitment)
	require.NoError(t, err)
	require.Equal(t, shard, got)

	// The last member expires; now the object is deleted with all members.
	pruned, freed, err = store.PruneBefore(t.Context(), time.Unix(1000, 0))
	require.NoError(t, err)
	require.Equal(t, n, pruned)
	require.Equal(t, n*shardBinarySize(shard), freed)
	_, deletes, objects = fake.count()
	require.Equal(t, 1, deletes)
	require.Zero(t, objects)
}

// TestPackedFailedObjectDeleteFreesNothing checks that the occupancy of every
// member is held while the object cannot be deleted, that one pass sends one
// DELETE for it, and that a later pass frees all members.
func TestPackedFailedObjectDeleteFreesNothing(t *testing.T) {
	const n = 3
	store, fake := newPackedStore(t, n)
	shard := packedTestShard(2)
	promises := make([]*PaymentPromise, n)
	for i := range promises {
		promises[i], _ = packedTestPromise(t)
	}
	putConcurrently(t, store, promises, shard)

	fake.deleteErr = &smithy.GenericAPIError{Code: "AccessDenied"}
	for pass := range 2 {
		pruned, freed, err := store.PruneBefore(t.Context(), time.Unix(100, 0))
		require.ErrorContains(t, err, "AccessDenied")
		require.Zero(t, pruned)
		require.Zero(t, freed)
		_, deletes, _ := fake.count()
		require.Equal(t, pass+1, deletes)
	}
	size, err := store.Size(t.Context())
	require.NoError(t, err)
	require.Equal(t, n*shardBinarySize(shard), size)

	fake.deleteErr = nil
	pruned, freed, err := store.PruneBefore(t.Context(), time.Unix(100, 0))
	require.NoError(t, err)
	require.Equal(t, n, pruned)
	require.Equal(t, n*shardBinarySize(shard), freed)
	_, _, objects := fake.count()
	require.Zero(t, objects)
	require.Empty(t, store.shards.packed.expired)
}

// TestPackedCorruptMemberMarkerDoesNotPinObject checks that a member whose
// marker cannot be decoded does not keep its object forever. Nothing can read
// a shard through such a marker, and pruning never expires it, so the object is
// deleted when its other members have expired.
func TestPackedCorruptMemberMarkerDoesNotPinObject(t *testing.T) {
	const n = 3
	store, fake := newPackedStore(t, n)
	shard := packedTestShard(2)
	promises := make([]*PaymentPromise, n)
	hashes := make([][]byte, n)
	for i := range promises {
		promises[i], hashes[i] = packedTestPromise(t)
	}
	putConcurrently(t, store, promises, shard)
	require.NoError(t, store.db.Set(shardKey(promises[0].Commitment, hashes[0]), []byte{0xff, 0xff, 0xff}, pebbledb.Sync))

	// Pruning still reports the corrupt marker.
	pruned, freed, err := store.PruneBefore(t.Context(), time.Unix(100, 0))
	require.ErrorIs(t, err, ErrStoreIntegrity)
	require.Equal(t, n-1, pruned)
	require.Equal(t, (n-1)*shardBinarySize(shard), freed)
	_, deletes, objects := fake.count()
	require.Equal(t, 1, deletes)
	require.Zero(t, objects)
	require.Empty(t, store.shards.packed.expired)
}

// TestPackedMembersExpireAcrossBatches checks that an object is deleted when the
// members of it expire in separate delete batches, and that a member of an
// object that is already gone is deleted.
func TestPackedMembersExpireAcrossBatches(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	promises := make([]*PaymentPromise, 2)
	shards := make([]markedShard, 2)
	hashes := make([][]byte, 2)
	for i := range promises {
		promises[i], hashes[i] = packedTestPromise(t)
	}
	putConcurrently(t, store, promises, packedTestShard(2))
	for i, promise := range promises {
		marker, closer, err := store.db.Get(shardKey(promise.Commitment, hashes[i]))
		require.NoError(t, err)
		shards[i] = markedShard{id: shardID{commitment: promise.Commitment, promiseHash: hashes[i]}, marker: bytes.Clone(marker)}
		require.NoError(t, closer.Close())
	}

	for i, want := range [][]int{nil, {0}, {0}} {
		successful, err := store.shards.DeleteBatch(t.Context(), shards[i%2:i%2+1])
		require.NoError(t, err)
		require.Equal(t, want, successful, "batch %d", i)
	}
	_, deletes, objects := fake.count()
	require.Equal(t, 1, deletes)
	require.Zero(t, objects)
}

// TestPackedPartialFlushOnTimer verifies a lone shard uploads via the flush
// timer rather than waiting for a full batch.
func TestPackedPartialFlushOnTimer(t *testing.T) {
	store, fake := newPackedStore(t, 8) // batch of 8, but only one shard arrives
	shard := packedTestShard(2)
	promise, hash := packedTestPromise(t)

	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))
	puts, _, objects := fake.count()
	require.Equal(t, 1, puts)
	require.Equal(t, 1, objects)
	has, err := store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.True(t, has)
}

// TestPackedFlushOnClose verifies Close uploads a still-partial batch.
func TestPackedFlushOnClose(t *testing.T) {
	store, fake := newPackedStore(t, 8)
	store.shards.packed.flushDelay = time.Hour // keep the timer from firing
	shard := packedTestShard(2)
	promise, _ := packedTestPromise(t)

	done := make(chan error, 1)
	go func() { done <- store.Put(t.Context(), promise, shard, promise.CreationTimestamp) }()

	// Give the Put time to enqueue, then close: Close flushes the partial batch.
	packed := store.shards.packed
	require.Eventually(t, func() bool {
		packed.mu.Lock()
		defer packed.mu.Unlock()
		return len(packed.queue) == 1
	}, time.Second, time.Millisecond)
	packed.Close()
	require.NoError(t, <-done)

	puts, _, objects := fake.count()
	require.Equal(t, 1, puts)
	require.Equal(t, 1, objects)
}

// TestPackedSurvivesRestart closes the store and reopens it through NewStore,
// so Pebble is reopened and the packed backend must be re-attached from the
// packed markers it finds. Every acknowledged shard was committed durably after
// its PUT, so no recovery step runs. Shards packed earlier stay readable and
// prunable after the operator sets shards_per_object back to 1 or switches to
// local mode; new writes then use that mode's plain path.
func TestPackedSurvivesRestart(t *testing.T) {
	const n = 3
	tests := []struct {
		name            string
		backend         string
		shardsPerObject int
		wantTag         shardBackendTag
	}{
		{"same setting", storageBackendObject, n, packedObjectBackendTag},
		{"packing turned off", storageBackendObject, 1, objectBackendTag},
		{"local mode", storageBackendLocal, 1, localBackendTag},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeS3()
			dial := dialObjectClient
			dialObjectClient = func(context.Context, ObjectStorageConfig) (s3ObjectClient, error) { return fake, nil }
			t.Cleanup(func() { dialObjectClient = dial })

			cfg := DefaultStoreConfig()
			cfg.Path = t.TempDir()
			cfg.StorageBackend = storageBackendObject
			cfg.ObjectStorage = testObjectStorageConfig()
			cfg.ObjectStorage.ChainID, cfg.ObjectStorage.ValidatorAddress = "test-chain", "test-validator"
			cfg.ObjectStorage.ShardsPerObject = n
			store, err := NewStore(t.Context(), cfg)
			require.NoError(t, err)
			shard := packedTestShard(2)
			promises := make([]*PaymentPromise, n)
			for i := range promises {
				promises[i], _ = packedTestPromise(t)
			}
			putConcurrently(t, store, promises, shard)
			require.NoError(t, store.Close())

			cfg.StorageBackend = tt.backend
			cfg.ObjectStorage.ShardsPerObject = tt.shardsPerObject
			store, err = NewStore(t.Context(), cfg)
			require.NoError(t, err)
			defer func() { require.NoError(t, store.Close()) }()
			require.NotNil(t, store.shards.packed, "packed markers re-attach the packed backend")
			require.True(t, store.shards.packedMarkersPresent)
			require.False(t, store.shards.objectMarkersPresent)

			for _, promise := range promises {
				got, err := store.Get(t.Context(), promise.Commitment)
				require.NoError(t, err)
				require.Equal(t, shard, got)
			}

			promise, hash := packedTestPromise(t)
			require.NoError(t, store.Put(t.Context(), promise, shard, time.Now().Add(time.Hour)))
			markerData, closer, err := store.db.Get(shardKey(promise.Commitment, hash))
			require.NoError(t, err)
			require.Equal(t, byte(tt.wantTag), markerData[1])
			require.NoError(t, closer.Close())

			pruned, _, err := store.PruneBefore(t.Context(), time.Now().Add(2*time.Hour))
			require.NoError(t, err)
			require.Equal(t, n+1, pruned)
			_, _, objects := fake.count()
			require.Zero(t, objects)
		})
	}
}

// TestPackedMissingObjectIsRepaired deletes a packed object out of band, as a
// bucket lifecycle rule might. Has must report the shard missing so the upload
// is retried, and the retry must store it again in a new object and release
// its membership of the old one.
func TestPackedMissingObjectIsRepaired(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	shard := packedTestShard(2)
	promise, hash := packedTestPromise(t)
	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))
	oldID := packedMarkerID(t, store, promise.Commitment, hash)

	fake.mu.Lock()
	clear(fake.objects)
	fake.mu.Unlock()
	has, err := store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.False(t, has)

	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))
	has, err = store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.True(t, has)
	got, err := store.Get(t.Context(), promise.Commitment)
	require.NoError(t, err)
	require.Equal(t, shard, got)
	require.NotEqual(t, oldID, packedMarkerID(t, store, promise.Commitment, hash))
	_, closer, err := store.db.Get(packMetaKey(oldID))
	require.ErrorIs(t, err, pebbledb.ErrNotFound, "the old object no longer lists the shard")
	if err == nil {
		_ = closer.Close()
	}

	pruned, _, err := store.PruneBefore(t.Context(), time.Unix(100, 0))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	_, _, objects := fake.count()
	require.Zero(t, objects)
}

// TestPackedMissingPlainShardIsRepaired stores a shard in its own object (a
// failed packed PUT falls back to that), deletes the object out of band, and
// retries with packing still on. The retry must write the shard again rather
// than trust its plain marker, or the server would sign for a missing shard.
func TestPackedMissingPlainShardIsRepaired(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	shard := packedTestShard(2)
	promise, hash := packedTestPromise(t)
	pruneAt := time.Now().Add(time.Hour)
	store.shards.packed.object.client = &failPackedPuts{fakeS3: fake}
	require.NoError(t, store.Put(t.Context(), promise, shard, pruneAt))
	store.shards.packed.object.client = fake

	fake.mu.Lock()
	clear(fake.objects)
	fake.mu.Unlock()
	has, err := store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.False(t, has)

	require.NoError(t, store.Put(t.Context(), promise, shard, pruneAt))
	has, err = store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.True(t, has)
	got, err := store.Get(t.Context(), promise.Commitment)
	require.NoError(t, err)
	require.Equal(t, shard, got)
}

// TestPackedBatchBoundsPruneSpread verifies a shard whose prune time is more
// than maxPackedPruneSpread from the pending batch's starts a new object, so a
// late member cannot keep early members' bytes in the bucket after their
// occupancy is released.
func TestPackedBatchBoundsPruneSpread(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	shard := packedTestShard(2)
	early, _ := packedTestPromise(t)
	late, lateHash := packedTestPromise(t)
	pruneAts := map[*PaymentPromise]time.Time{
		early: time.Unix(60, 0),
		late:  time.Unix(60, 0).Add(maxPackedPruneSpread + time.Minute),
	}
	var wg sync.WaitGroup
	for promise, pruneAt := range pruneAts {
		wg.Go(func() {
			require.NoError(t, store.Put(t.Context(), promise, shard, pruneAt))
		})
	}
	wg.Wait()
	puts, _, objects := fake.count()
	require.Equal(t, 2, puts, "shards pruned far apart are not packed together")
	require.Equal(t, 2, objects)

	// Pruning the early shard deletes its object right away.
	pruned, _, err := store.PruneBefore(t.Context(), time.Unix(120, 0))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	_, deletes, objects := fake.count()
	require.Equal(t, 1, deletes)
	require.Equal(t, 1, objects)
	has, err := store.Has(t.Context(), late.Commitment, lateHash)
	require.NoError(t, err)
	require.True(t, has)
}

func packedMarkerID(t *testing.T, store *Store, commitment Commitment, hash []byte) [packIDSize]byte {
	t.Helper()
	marker, closer, err := store.db.Get(shardKey(commitment, hash))
	require.NoError(t, err)
	defer closer.Close()
	packID, _, _, err := decodePackedShardMarker(marker)
	require.NoError(t, err)
	return packID
}

// TestPackedLargeShardBypassesPacking verifies a shard above
// maxPackedShardBytes is stored in its own object right away.
func TestPackedLargeShardBypassesPacking(t *testing.T) {
	store, fake := newPackedStore(t, 8)
	store.shards.packed.flushDelay = time.Hour // a packed write would block
	shard := &types.BlobShard{Rlcs: []byte("rlc"), Rows: []*types.BlobRow{{Data: make([]byte, maxPackedShardBytes)}}}
	promise, hash := packedTestPromise(t)
	require.NoError(t, store.Put(t.Context(), promise, shard, time.Now().Add(time.Hour)))

	markerData, closer, err := store.db.Get(shardKey(promise.Commitment, hash))
	require.NoError(t, err)
	require.Equal(t, byte(objectBackendTag), markerData[1])
	require.NoError(t, closer.Close())
	puts, _, _ := fake.count()
	require.Equal(t, 1, puts)
}

// TestPackedFailedPutFallsBackPerShard verifies a failed packed PUT fails no
// upload in the batch: each member is then stored in its own object.
func TestPackedFailedPutFallsBackPerShard(t *testing.T) {
	const n = 3
	store, fake := newPackedStore(t, n)
	store.shards.packed.object.client = &failPackedPuts{fakeS3: fake}
	shard := packedTestShard(2)
	promises := make([]*PaymentPromise, n)
	for i := range promises {
		promises[i], _ = packedTestPromise(t)
		// Plain object PUTs need a prune time after the PUT can finish.
		promises[i].CreationTimestamp = time.Now().Add(time.Hour)
	}
	putConcurrently(t, store, promises, shard)

	for _, promise := range promises {
		hash, err := promise.Hash()
		require.NoError(t, err)
		markerData, closer, err := store.db.Get(shardKey(promise.Commitment, hash))
		require.NoError(t, err)
		require.Equal(t, byte(objectBackendTag), markerData[1])
		require.NoError(t, closer.Close())
		got, err := store.Get(t.Context(), promise.Commitment)
		require.NoError(t, err)
		require.Equal(t, shard, got)
	}
}

// failPackedPuts fails every PUT of a packed object and passes others through.
type failPackedPuts struct{ *fakeS3 }

func (f *failPackedPuts) PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if strings.Contains(aws.ToString(in.Key), "/"+packsSubdir+"/") {
		return nil, fmt.Errorf("slow down")
	}
	return f.fakeS3.PutObject(ctx, in, opts...)
}

func TestPackedUploadTimeoutScalesWithSize(t *testing.T) {
	require.Equal(t, 30*time.Second, packedUploadTimeout(30*time.Second, 0))
	require.Equal(t, 62*time.Second, packedUploadTimeout(30*time.Second, maxPackedObjectBytes))
}

// TestPackedFailedPutKeepsFallbackMarker verifies a failed object PUT surfaces the
// error and stores no payload. The fallback object marker stays, so pruning
// deletes anything the failed fallback PUT left in the bucket.
func TestPackedFailedPutKeepsFallbackMarker(t *testing.T) {
	store, _ := newPackedStore(t, 2)
	store.shards.packed.object.client = &s3ObjectClientStub{
		putObject: func(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
			return nil, fmt.Errorf("put failed")
		},
		headObject: func(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
			return nil, &smithy.GenericAPIError{Code: "NotFound"}
		},
	}
	promise, hash := packedTestPromise(t)
	err := store.Put(t.Context(), promise, packedTestShard(2), time.Now().Add(time.Hour))
	require.ErrorContains(t, err, "put failed")

	has, accounted, err := store.shardStatus(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.False(t, has)
	require.True(t, accounted)
}

// TestPackedEnqueueIdempotent verifies a repeated write of an already-packed
// shard stores nothing new, so it can never be packed twice and strand a member.
func TestPackedEnqueueIdempotent(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	shard := packedTestShard(2)
	promise, hash := packedTestPromise(t)

	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))
	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))
	puts, _, objects := fake.count()
	require.Equal(t, 1, puts)
	require.Equal(t, 1, objects)

	has, err := store.Has(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.True(t, has)
}

// TestPackedConcurrentClose verifies that a second Close does not return (and so
// cannot let the database close) while the first Close's upload is in flight.
func TestPackedConcurrentClose(t *testing.T) {
	store, _ := newPackedStore(t, 2)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	store.shards.packed.object.client = &fakeBlockingS3{fakeS3: newFakeS3(), release: release, entered: entered}
	promise, _ := packedTestPromise(t)

	go func() { _ = store.Put(t.Context(), promise, packedTestShard(2), promise.CreationTimestamp) }()
	<-entered // the upload is now blocked inside PutObject

	var wg sync.WaitGroup
	returned := make(chan struct{}, 2)
	for range 2 {
		wg.Go(func() { store.shards.packed.Close(); returned <- struct{}{} })
	}
	select {
	case <-returned:
		t.Fatal("Close returned while an upload was still in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	wg.Wait()
}

type fakeBlockingS3 struct {
	*fakeS3
	release <-chan struct{}
	entered chan struct{}
}

func (f *fakeBlockingS3) PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	select {
	case f.entered <- struct{}{}:
	default:
	}
	<-f.release
	return f.fakeS3.PutObject(ctx, in, opts...)
}

// TestPackedMemberRestoredElsewhere checks that a shard stored again outside its
// packed object no longer holds the markers and occupancy of the other members.
func TestPackedMemberRestoredElsewhere(t *testing.T) {
	store, fake := newPackedStore(t, 2)
	shard := packedTestShard(2)
	moved, _ := packedTestPromise(t)
	kept, _ := packedTestPromise(t)
	putConcurrently(t, store, []*PaymentPromise{moved, kept}, shard)

	fake.mu.Lock()
	clear(fake.objects)
	fake.mu.Unlock()
	store.shards.packed.shardsPerObject = 1
	require.NoError(t, store.Put(t.Context(), moved, shard, time.Now().Add(time.Hour)))

	_, _, err := store.PruneBefore(t.Context(), time.Now().Add(2*time.Hour))
	require.NoError(t, err)
	size, err := store.Size(t.Context())
	require.NoError(t, err)
	require.Zero(t, size)
}

// slowDeleteS3 delays each DELETE until uploaded is closed, for at most 50ms.
type slowDeleteS3 struct {
	*fakeS3
	started  chan struct{}
	once     sync.Once
	uploaded chan struct{}
}

func (s *slowDeleteS3) DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, opts ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	s.once.Do(func() { close(s.started) })
	select {
	case <-s.uploaded:
	case <-time.After(50 * time.Millisecond):
	}
	return s.fakeS3.DeleteObject(ctx, in, opts...)
}

// TestPackedUploadDuringPrune checks that an upload does not wait for all the
// object deletions of a prune batch.
func TestPackedUploadDuringPrune(t *testing.T) {
	store, fake := newPackedStore(t, 1)
	store.shards.packed.shardsPerObject = 2
	store.shards.packed.flushDelay = time.Millisecond
	shard := packedTestShard(2)
	const objects = 20
	for range objects {
		promise, _ := packedTestPromise(t)
		require.NoError(t, store.Put(t.Context(), promise, shard, time.Unix(100, 0)))
	}
	slow := &slowDeleteS3{fakeS3: fake, started: make(chan struct{}), uploaded: make(chan struct{})}
	store.shards.packed.object.client = slow

	pruned := make(chan error, 1)
	go func() {
		_, _, err := store.PruneBefore(context.Background(), time.Unix(200, 0))
		pruned <- err
	}()
	<-slow.started
	promise, _ := packedTestPromise(t)
	require.NoError(t, store.Put(t.Context(), promise, shard, time.Now().Add(time.Hour)))
	_, deletes, _ := fake.count()
	close(slow.uploaded)
	require.NoError(t, <-pruned)
	require.Less(t, deletes, objects)
}
