package fibre

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	fibregrpc "github.com/celestiaorg/celestia-app/v13/fibre/internal/grpc"
	"github.com/celestiaorg/celestia-app/v13/fibre/state"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/field"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/merkle"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
	core "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/stats"
)

// blockingBackend signals each Get on entered and blocks it until release is closed.
type blockingBackend struct {
	shardBackend
	entered chan struct{}
	release chan struct{}
}

func (b *blockingBackend) Get(ctx context.Context, commitment Commitment, promiseHash []byte) (*types.BlobShard, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.shardBackend.Get(ctx, commitment, promiseHash)
}

// TestStoreGetReportsRecordedSize: get reports the largest recorded size of the
// commitment's shards before reading any payload, and nothing when none exist.
func TestStoreGetReportsRecordedSize(t *testing.T) {
	store := NewMemoryStore(DefaultStoreConfig())
	backend := &blockingBackend{shardBackend: store.shards.primary, entered: make(chan struct{}, 1), release: make(chan struct{})}
	store.shards.primary = backend

	promise, _ := packedTestPromise(t)
	small, large := packedTestShard(1), packedTestShard(3)
	require.NoError(t, store.Put(t.Context(), promise, small, promise.CreationTimestamp))
	other := &PaymentPromise{ // another promise for the same commitment
		ChainID:           promise.ChainID,
		SignerKey:         promise.SignerKey,
		Commitment:        promise.Commitment,
		CreationTimestamp: time.Unix(2, 0),
		Signature:         promise.Signature,
	}
	require.NoError(t, store.Put(t.Context(), other, large, other.CreationTimestamp))

	var reported int64
	done := make(chan error, 1)
	go func() {
		_, err := store.get(t.Context(), promise.Commitment, func(size int64) { reported = size })
		done <- err
	}()
	<-backend.entered
	require.Equal(t, shardBinarySize(large), reported, "reported before the payload read")
	close(backend.release)
	require.NoError(t, <-done)

	called := false
	_, err := store.get(t.Context(), Commitment{0xff}, func(int64) { called = true })
	require.ErrorIs(t, err, ErrStoreNotFound)
	require.False(t, called)

	// A marker without a readable size next to a sized one leaves the size
	// unknown; the sized shard is still served.
	for name, marker := range map[string][]byte{"legacy": {}, "malformed": {shardMarkerVersion}} {
		t.Run(name, func(t *testing.T) {
			store := NewMemoryStore(DefaultStoreConfig())
			promise, _ := packedTestPromise(t)
			require.NoError(t, store.Put(t.Context(), promise, small, promise.CreationTimestamp))
			require.NoError(t, store.db.Set(shardKey(promise.Commitment, []byte{0xff}), marker, pebbledb.Sync))

			called := false
			got, err := store.get(t.Context(), promise.Commitment, func(int64) { called = true })
			require.NoError(t, err)
			require.Len(t, got.Rows, len(small.Rows))
			require.False(t, called)
		})
	}
}

// compressionStats counts the messages a client receives and how many of them
// arrived compressed.
type compressionStats struct {
	received, compressed atomic.Int32
}

func (c *compressionStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

func (c *compressionStats) HandleRPC(_ context.Context, s stats.RPCStats) {
	if p, ok := s.(*stats.InPayload); ok {
		c.received.Add(1)
		if p.CompressedLength != p.Length {
			c.compressed.Add(1)
		}
	}
}

func (c *compressionStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (c *compressionStats) HandleConn(context.Context, stats.ConnStats) {}

// TestServerDownloadShrinksReservation: small downloads lower their max-message
// admission reservation before reading the shard, so many run at once under a
// budget that fits only one max message. Responses stay uncompressed even when
// the request is gzip-compressed, as a compressed copy would not be counted.
func TestServerDownloadShrinksReservation(t *testing.T) {
	const n = 8
	var store *Store
	var backend *blockingBackend
	deps := newFakeDeps()
	cfg := DefaultServerConfig()
	cfg.ServerListenAddress, cfg.UnlimitedBudget = "127.0.0.1:0", true
	cfg.MaxRequestMemory = int64(cfg.MaxMessageSize) * 3 / 2 // fits one max reservation, not two
	cfg.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg.StateClientFn = func() (state.Client, error) { return deps, nil }
	cfg.SignerFn = func(string) (core.PrivValidator, error) { return deps, nil }
	cfg.StoreFn = func(_ context.Context, scfg StoreConfig) (*Store, error) {
		store = NewMemoryStore(scfg)
		backend = &blockingBackend{shardBackend: store.shards.primary, entered: make(chan struct{}, n), release: make(chan struct{})}
		store.shards.primary = backend
		return store, nil
	}
	srv, err := NewServer(cfg)
	require.NoError(t, err)
	require.NoError(t, srv.Start(t.Context()))
	t.Cleanup(func() { _ = srv.Stop(context.Background()) })
	release := sync.OnceFunc(func() { close(backend.release) })
	t.Cleanup(release) // runs before Stop, which waits for blocked downloads

	promise, _ := packedTestPromise(t)
	shard := packedTestShard(2)
	require.NoError(t, store.Put(t.Context(), promise, shard, promise.CreationTimestamp))

	compression := &compressionStats{}
	conn, err := grpclib.NewClient(srv.ListenAddress(), grpclib.WithStatsHandler(compression), grpclib.WithTransportCredentials(credentials.NewTLS(&tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // self-signed identity cert
		MinVersion:         tls.VersionTLS13,
	})))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := types.NewFibreClient(conn)
	req := &types.DownloadShardRequest{BlobId: NewBlobID(0, promise.Commitment)}

	done := make(chan error, n)
	for range n {
		go func() {
			_, err := client.DownloadShard(context.Background(), req, grpclib.UseCompressor(gzip.Name))
			done <- err
		}()
		select {
		case <-backend.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("download not admitted while others read their shards")
		}
	}
	require.EqualValues(t, n*downloadReservation(shardBinarySize(shard)), srv.grpc.Stats().ReservedBytes)

	release()
	for range n {
		require.NoError(t, <-done)
	}
	require.EqualValues(t, n, compression.received.Load())
	require.Zero(t, compression.compressed.Load(), "download responses must not be compressed")
}

func TestDownloadReservationReadBuffer(t *testing.T) {
	for _, size := range []int64{64 << 10, objectReadBufferSize, 2 * objectReadBufferSize} {
		require.Equal(t, min(size, objectReadBufferSize), downloadReservation(size)-3*size-objectConnMemory)
	}
}

// TestDownloadReservationBoundsWorstShard: the worst valid shard for its size,
// MaxRowsPerValidator rows of MinRowSize bytes, each with a MerkleProofDepth
// proof, allocates at most downloadReservation(size) when read from either
// backend and marshaled as a DownloadShardResponse.
func TestDownloadReservationBoundsWorstShard(t *testing.T) {
	p := DefaultProtocolParams
	shard := &types.BlobShard{Rlcs: make([]byte, p.Rows*field.GF128Size), Rows: make([]*types.BlobRow, p.MaxRowsPerValidator())}
	for i := range shard.Rows {
		proof := make([][]byte, p.MerkleProofDepth())
		for j := range proof {
			proof[j] = make([]byte, merkle.NodeSize)
		}
		shard.Rows[i] = &types.BlobRow{Index: uint32(i), Data: make([]byte, p.MinRowSize), Proof: proof}
	}
	size := shardBinarySize(shard)
	var file bytes.Buffer
	require.NoError(t, writeShardBinary(&file, shard))

	var commitment Commitment
	promiseHash := []byte{1}
	local, err := newLocalBackend("/store", vfs.NewMem())
	require.NoError(t, err)
	require.NoError(t, local.Put(t.Context(), commitment, promiseHash, shard))
	object := newObjectBackend(&s3ObjectClientStub{getObject: func(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
		return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(file.Bytes()))}, nil
	}}, objectNamespace{Bucket: "bucket"})
	codec := fibregrpc.NewServerCodec(p.MaxRowsPerValidator(), p.MerkleProofDepth())

	// TotalAlloc is process-wide, so take the least of a few runs to drop
	// allocations by other goroutines. The local read uses no object buffers,
	// and the stub opens no connection, so neither is measured.
	limits := map[shardBackend]int64{
		local:  downloadReservation(size) - objectReadBufferSize - objectConnMemory,
		object: downloadReservation(size) - objectConnMemory,
	}
	for _, backend := range []shardBackend{local, object} {
		allocated := int64(math.MaxInt64)
		for range 5 {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			read, err := backend.Get(t.Context(), commitment, promiseHash)
			require.NoError(t, err)
			resp, err := codec.Marshal(&types.DownloadShardResponse{Shard: read})
			require.NoError(t, err)
			runtime.ReadMemStats(&after)
			resp.Free()
			allocated = min(allocated, int64(after.TotalAlloc-before.TotalAlloc))
		}
		require.LessOrEqual(t, allocated, limits[backend], "backend 0x%02x: %.2fx the stored size", backend.backendTag(), float64(allocated)/float64(size))
	}
}
