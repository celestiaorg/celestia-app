package fibre

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestServerPruneContinuesAfterLocalFailure(t *testing.T) {
	for _, failures := range []int{1, maxPruneBatchSize} {
		t.Run(fmt.Sprint(failures), func(t *testing.T) {
			store := newMarkerTestStore(t)
			local := storeLocalBackend(t, store)
			backend := &failingDeleteBackend{shardBackend: local, failures: failures, attempts: make(map[uint64]int)}
			commitment := generateCommitment()
			pruneAt := time.Now().Add(-time.Hour)
			const total = maxPruneBatchSize + 2
			var size int64
			for i := range total {
				hash := binary.BigEndian.AppendUint64(nil, uint64(i))
				size = writeMarkerTestShard(t, store, commitment, hash)
				setPruneEntry(t, store, pruneAt, commitment, hash, encodeShardMarkerForBackend(localBackendTag, size))
			}
			futureHash := binary.BigEndian.AppendUint64(nil, total)
			writeMarkerTestShard(t, store, commitment, futureHash)
			setPruneEntry(t, store, pruneAt.Add(2*time.Hour), commitment, futureHash, encodeShardMarkerForBackend(localBackendTag, size))
			store.shards.primary = backend
			occ := newOccupancy(unlimitedBudget)
			occ.seed((total + 1) * size)
			metrics, err := newServerMetrics(noop.NewMeterProvider().Meter("prune-test"), occ)
			require.NoError(t, err)
			server := &Server{store: store, occ: occ, metrics: metrics, log: slog.Default()}
			for pass := 1; pass <= 2; pass++ {
				server.prune(t.Context())
				require.Equal(t, int64(failures+1)*size, occ.usage())
				for i := range total {
					hash := binary.BigEndian.AppendUint64(nil, uint64(i))
					requirePruneEntry(t, store, pruneAt, commitment, hash, i < failures)
					has, err := local.Has(t.Context(), commitment, hash)
					require.NoError(t, err)
					require.Equal(t, i < failures, has)
					wantAttempts := 1
					if i < failures {
						wantAttempts = pass
					}
					require.Equal(t, wantAttempts, backend.attempts[uint64(i)])
				}
			}
			require.Zero(t, backend.attempts[total])
			requirePruneEntry(t, store, pruneAt.Add(2*time.Hour), commitment, futureHash, true)
			backend.failures = 0
			server.prune(t.Context())
			server.prune(t.Context())
			require.Equal(t, size, occ.usage())
			for i := range failures {
				hash := binary.BigEndian.AppendUint64(nil, uint64(i))
				requirePruneEntry(t, store, pruneAt, commitment, hash, false)
				require.Equal(t, 3, backend.attempts[uint64(i)])
			}
		})
	}
}

// TestServerPruneLocalFailureWithObjectRequest verifies that local and object deletion failures do not block later batches.
// It also checks that cancellation stops the pass and retries release occupancy only after successful deletion.
func TestServerPruneLocalFailureWithObjectRequest(t *testing.T) {
	for _, outcome := range []string{"success", "request failure", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			store := newMarkerTestStore(t)
			commitment := generateCommitment()
			pruneAt := time.Now().Add(-time.Hour)
			backend := &failingDeleteBackend{shardBackend: store.shards.primary, failures: 1, attempts: make(map[uint64]int)}
			store.shards.primary = backend
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			requests := 0
			store.shards.secondary = newObjectBackend(&s3ObjectClientStub{
				deleteObjects: func(context.Context, *s3.DeleteObjectsInput, ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
					requests++
					if outcome == "cancelled" {
						cancel()
						return nil, ctx.Err()
					}
					if outcome == "request failure" {
						return nil, errors.New("request failed")
					}
					return &s3.DeleteObjectsOutput{}, nil
				},
			}, objectNamespace{Bucket: "bucket", Prefix: "prefix", ChainID: "chain", ValidatorAddress: "validator"})
			for i := range maxPruneBatchSize + 1 {
				tag := localBackendTag
				if i == 1 {
					tag = objectBackendTag
				}
				hash := binary.BigEndian.AppendUint64(nil, uint64(i))
				setPruneEntry(t, store, pruneAt, commitment, hash, encodeShardMarkerForBackend(tag, 1))
			}
			occ := newOccupancy(unlimitedBudget)
			occ.seed(maxPruneBatchSize + 1)
			metrics, err := newServerMetrics(noop.NewMeterProvider().Meter("prune-test"), occ)
			require.NoError(t, err)
			server := &Server{store: store, occ: occ, metrics: metrics, log: slog.Default()}
			server.prune(ctx)
			require.Equal(t, 1, requests)
			require.Equal(t, 1, backend.attempts[0])
			if outcome == "cancelled" {
				require.Equal(t, int64(3), occ.usage())
				require.Zero(t, backend.attempts[maxPruneBatchSize])
			} else {
				want := int64(1)
				if outcome == "request failure" {
					want++
				}
				require.Equal(t, want, occ.usage())
				require.Equal(t, 1, backend.attempts[maxPruneBatchSize])
			}
			for i := range maxPruneBatchSize + 1 {
				hash := binary.BigEndian.AppendUint64(nil, uint64(i))
				retained := i == 0 || (outcome != "success" && i == 1) || (outcome == "cancelled" && i == maxPruneBatchSize)
				requirePruneEntry(t, store, pruneAt, commitment, hash, retained)
			}
			if outcome == "request failure" {
				outcome = "success"
				server.prune(t.Context())
				server.prune(t.Context())
				require.Equal(t, int64(1), occ.usage())
				require.Equal(t, 2, requests)
				requirePruneEntry(t, store, pruneAt, commitment, binary.BigEndian.AppendUint64(nil, 1), false)
			}
		})
	}
}

type failingDeleteBackend struct {
	shardBackend
	failures int
	attempts map[uint64]int
}

func (b *failingDeleteBackend) Delete(ctx context.Context, commitment Commitment, hash []byte) error {
	id := binary.BigEndian.Uint64(hash)
	b.attempts[id]++
	if id < uint64(b.failures) {
		return os.ErrPermission
	}
	return b.shardBackend.Delete(ctx, commitment, hash)
}

// TestPruneRemovesCancelledObjectUpload verifies that an object PUT that lands
// in the bucket after its request is cancelled is still pruned, and that its
// reservation is held until then and released once.
func TestPruneRemovesCancelledObjectUpload(t *testing.T) {
	server, promise, hash, shard := newObjectUploadTest(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake := newFakeS3()
	server.store.shards = newRoutedStorage(newObjectBackend(&landThenCancelS3{fakeS3: fake, cancel: cancel}, objectNamespace{Bucket: "bucket"}), nil)
	pruneAt := time.Now().Add(time.Hour)

	err := server.storeShard(ctx, server.log, promise, hash, pruneAt, shard)
	require.Equal(t, codes.Canceled, status.Code(err))
	_, _, objects := fake.count()
	require.Equal(t, 1, objects, "the cancelled PUT landed")
	require.Equal(t, shardBinarySize(shard), server.occ.usage())

	pruned, freed, err := server.store.PruneBefore(t.Context(), pruneAt.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, 1, pruned)
	server.occ.release(freed)
	_, _, objects = fake.count()
	require.Zero(t, objects)
	require.Zero(t, server.occ.usage())
}

// TestObjectUploadRetryAfterFailedPut verifies that a retry of a promise whose
// object PUT failed reuses the reservation its marker holds, so the shard is
// counted once and released once.
func TestObjectUploadRetryAfterFailedPut(t *testing.T) {
	server, promise, hash, shard := newObjectUploadTest(t)
	fake := newFakeS3()
	fail := true
	client := &s3ObjectClientStub{
		putObject: func(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
			if fail {
				return nil, errors.New("put failed")
			}
			return fake.PutObject(ctx, in, opts...)
		},
		headObject:    fake.HeadObject,
		deleteObjects: fake.DeleteObjects,
	}
	server.store.shards = newRoutedStorage(newObjectBackend(client, objectNamespace{Bucket: "bucket"}), nil)
	pruneAt := time.Now().Add(time.Hour)
	size := shardBinarySize(shard)

	require.Equal(t, codes.Internal, status.Code(server.storeShard(t.Context(), server.log, promise, hash, pruneAt, shard)))
	require.Equal(t, size, server.occ.usage())
	fail = false
	require.NoError(t, server.storeShard(t.Context(), server.log, promise, hash, pruneAt, shard))
	require.Equal(t, size, server.occ.usage())
	stored, err := server.store.Size(t.Context())
	require.NoError(t, err)
	require.Equal(t, size, stored)

	_, freed, err := server.store.PruneBefore(t.Context(), pruneAt.Add(time.Minute))
	require.NoError(t, err)
	server.occ.release(freed)
	require.Zero(t, server.occ.usage())
	_, _, objects := fake.count()
	require.Zero(t, objects)
}

// TestObjectUploadNearPruneTime verifies that a shard whose prune time is due
// before its PUT could safely finish is rejected before anything is indexed or
// sent, so the pruner can never delete its key while the PUT can still land.
func TestObjectUploadNearPruneTime(t *testing.T) {
	server, promise, hash, shard := newObjectUploadTest(t)
	fake := newFakeS3()
	server.store.shards = newRoutedStorage(newObjectBackend(fake, objectNamespace{Bucket: "bucket"}), nil)

	err := server.storeShard(t.Context(), server.log, promise, hash, time.Now().Add(objectPutPruneMargin/2), shard)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	puts, _, _ := fake.count()
	require.Zero(t, puts)
	require.Zero(t, server.occ.usage())
	_, accounted, err := server.store.shardStatus(t.Context(), promise.Commitment, hash)
	require.NoError(t, err)
	require.False(t, accounted)
}

// newObjectUploadTest returns an upload server with a verified promise and
// shard ready for storeShard.
func newObjectUploadTest(t *testing.T) (*Server, *PaymentPromise, []byte, *types.BlobShard) {
	t.Helper()
	server, request := newCoordinatedUploadTest(t)
	req := request(0)
	var promise PaymentPromise
	require.NoError(t, promise.FromProto(req.Promise))
	hash, err := promise.Hash()
	require.NoError(t, err)
	return server, &promise, hash, req.Shard
}

// landThenCancelS3 stores the object, then cancels the request before the
// response arrives, as when a client goes away after S3 has the whole body.
type landThenCancelS3 struct {
	*fakeS3
	cancel context.CancelFunc
}

func (f *landThenCancelS3) PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if _, err := f.fakeS3.PutObject(ctx, in, opts...); err != nil {
		return nil, err
	}
	f.cancel()
	return nil, ctx.Err()
}
