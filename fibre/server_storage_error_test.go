package fibre

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestStorageErrorsStayInServerLogs(t *testing.T) {
	for _, stage := range []string{"download", "cancelled download", "expired download", "presence", "locked presence", "write", "cancelled write", "expired write"} {
		t.Run(stage, func(t *testing.T) {
			server, request := newCoordinatedUploadTest(t)
			req := request(0)
			var promise PaymentPromise
			require.NoError(t, promise.FromProto(req.Promise))
			hash, err := promise.Hash()
			require.NoError(t, err)
			const endpoint = "https://private-account.r2.cloudflarestorage.com/private-bucket/private-prefix/shard"
			backendErr := &url.Error{Op: "storage", URL: endpoint, Err: errors.New("connection refused")}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			backend := &failingRPCBackend{shardBackend: server.store.shards.primary, err: backendErr}
			if stage == "cancelled download" {
				backend.onGet = func() { cancel(context.Canceled) }
			}
			if stage == "expired download" {
				backend.onGet = func() { cancel(context.DeadlineExceeded) }
			}
			if stage == "cancelled write" {
				backend.onPut = func() { cancel(context.Canceled) }
			}
			if stage == "expired write" {
				backend.onPut = func() { cancel(context.DeadlineExceeded) }
			}
			server.store.shards.primary = backend
			var logs strings.Builder
			server.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			if !strings.HasSuffix(stage, "write") {
				require.NoError(t, server.store.db.Set(shardKey(promise.Commitment, hash), encodeShardMarkerForBackend(localBackendTag, 1), pebbledb.NoSync))
			}
			var want string
			wantCode := codes.Internal
			switch stage {
			case "download":
				_, err = server.DownloadShard(t.Context(), &types.DownloadShardRequest{BlobId: NewBlobID(0, promise.Commitment)})
				want = "failed to retrieve blob shard"
			case "cancelled download", "expired download":
				_, err = server.DownloadShard(ctx, &types.DownloadShardRequest{BlobId: NewBlobID(0, promise.Commitment)})
				want, wantCode = "blob shard read aborted", codes.Canceled
				if stage == "expired download" {
					wantCode = codes.DeadlineExceeded
					require.Contains(t, logs.String(), "level=WARN")
				} else {
					require.NotContains(t, logs.String(), "level=WARN")
				}
				require.NotContains(t, logs.String(), "level=ERROR")
			case "presence":
				_, err = server.UploadShard(t.Context(), req)
				want = "failed to check if store has the commitment"
			case "locked presence":
				err = server.storeShard(t.Context(), server.log, &promise, hash, time.Now(), req.Shard)
				want = "failed to check if store has the commitment"
			case "write", "cancelled write", "expired write":
				_, err = server.UploadShard(ctx, req)
				want = "failed to store upload data"
				if stage == "cancelled write" {
					want, wantCode = "store upload aborted", codes.Canceled
				}
				if stage == "expired write" {
					want, wantCode = "store upload aborted", codes.DeadlineExceeded
				}
			}
			require.Equal(t, wantCode, status.Code(err))
			require.Equal(t, want, status.Convert(err).Message())
			require.Contains(t, logs.String(), endpoint)
			require.Zero(t, server.occ.usage())
		})
	}
}

type failingRPCBackend struct {
	shardBackend
	err   error
	onGet func()
	onPut func()
}

func (b *failingRPCBackend) Get(context.Context, Commitment, []byte) (*types.BlobShard, error) {
	if b.onGet != nil {
		b.onGet()
	}
	return nil, b.err
}

func (b *failingRPCBackend) Has(context.Context, Commitment, []byte) (bool, error) {
	return false, b.err
}

func (b *failingRPCBackend) Put(context.Context, Commitment, []byte, *types.BlobShard) error {
	if b.onPut != nil {
		b.onPut()
	}
	return b.err
}

// An upload shed because every shard write slot stayed busy must reach the
// client as ResourceExhausted with a retry hint, so it backs off and retries.
func TestUploadShardWritesBusyIsResourceExhausted(t *testing.T) {
	defer func(wait time.Duration) { shardWriteWait = wait }(shardWriteWait)
	shardWriteWait = 10 * time.Millisecond
	server, request := newCoordinatedUploadTest(t)
	local, err := server.store.shards.localBackend()
	require.NoError(t, err)
	require.True(t, local.writes.TryAcquire(maxShardWriteBytes))

	_, err = server.UploadShard(t.Context(), request(0))
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, "fibre shard writes busy", status.Convert(err).Message())
	var retry *errdetails.RetryInfo
	for _, d := range status.Convert(err).Details() {
		if ri, ok := d.(*errdetails.RetryInfo); ok {
			retry = ri
		}
	}
	require.NotNil(t, retry)
	require.Positive(t, retry.GetRetryDelay().AsDuration())
	require.Zero(t, server.occ.usage())
}
