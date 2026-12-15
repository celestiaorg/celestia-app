package fibre

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	fibregrpc "github.com/celestiaorg/celestia-app/v13/fibre/internal/grpc"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DownloadShard handles the [types.FibreServer.DownloadShard] RPC call.
// It retrieves [types.BlobShard] for the given blob ID.
func (s *Server) DownloadShard(ctx context.Context, req *types.DownloadShardRequest) (_ *types.DownloadShardResponse, err error) {
	ctx, span := s.tracer.Start(ctx, "fibre.Server.DownloadShard")
	defer span.End()

	var shardSize int64
	downloadShardDone := s.metrics.observeDownloadShard(ctx)
	defer func() { downloadShardDone(shardSize, err) }()

	// unmarshal and validate blob ID
	var id BlobID
	if err := id.UnmarshalBinary(req.BlobId); err != nil {
		s.log.ErrorContext(ctx, "invalid blob ID", "error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid blob ID")
		return nil, status.Error(grpccodes.InvalidArgument, fmt.Sprintf("invalid blob ID: %v", err))
	}

	// validate blob version is supported
	if _, err := BlobConfigForVersion(id.Version()); err != nil {
		s.log.ErrorContext(ctx, "unsupported blob version", "version", id.Version(), "error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "unsupported blob version")
		return nil, status.Error(grpccodes.InvalidArgument, fmt.Sprintf("unsupported blob version: %v", err))
	}

	// retrieve blob shard from storage using commitment
	storeGetStart := time.Now()
	// Admission reserved a max message for this request; lower it to what this
	// shard can hold before the payload is read.
	blobShard, err := s.store.get(ctx, id.Commitment(), func(size int64) {
		fibregrpc.ShrinkReservation(ctx, downloadReservation(size))
	})
	s.metrics.observeStoreOp(ctx, s.metrics.storeGetDuration, storeGetStart, err == nil)
	if err != nil {
		if errors.Is(err, ErrStoreNotFound) {
			s.log.DebugContext(ctx, "no blob shard found for commitment", "blob_commitment", id.Commitment().String())
			span.SetStatus(codes.Error, "no blob shard found")
			return nil, status.Error(grpccodes.NotFound, fmt.Sprintf("no blob shard found for commitment %s", id.Commitment().String()))
		}
		// The request context ended the read. A client cancel is routine (clients
		// drop remaining requests once they have enough shards); a deadline is not.
		if ctxErr := context.Cause(ctx); ctxErr != nil {
			code := cancellationCode(ctxErr)
			level := slog.LevelWarn
			if code == grpccodes.Canceled {
				level = slog.LevelDebug
			}
			s.log.Log(ctx, level, "blob shard read aborted", "blob_commitment", id.Commitment().String(), "cause", ctxErr, "error", err)
			span.RecordError(err)
			span.SetStatus(codes.Error, "blob shard read aborted")
			return nil, status.Error(code, "blob shard read aborted")
		}
		s.log.ErrorContext(ctx, "failed to retrieve blob shard", "blob_commitment", id.Commitment().String(), "error", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "failed to retrieve blob shard")
		return nil, status.Error(grpccodes.Internal, "failed to retrieve blob shard")
	}

	var rowSize int
	if len(blobShard.Rows) > 0 && len(blobShard.Rows[0].Data) > 0 {
		rowSize = len(blobShard.Rows[0].Data)
	}
	span.AddEvent("shard_read", trace.WithAttributes(
		attribute.Int("row_count", len(blobShard.Rows)),
		attribute.Int("row_size", rowSize),
	))

	for _, row := range blobShard.Rows {
		shardSize += int64(len(row.Data))
	}

	s.metrics.downloadShardBytes.Add(ctx, shardSize)
	s.log.InfoContext(ctx, "download successful",
		"blob_commitment", id.Commitment().String(),
		"rows", len(blobShard.Rows),
		"row_size", rowSize,
	)

	span.SetStatus(codes.Ok, "")
	return &types.DownloadShardResponse{
		Shard: blobShard,
	}, nil
}

// downloadReservation bounds the memory a download of a shard stored in size
// bytes holds until its response is queued: the shard's bytes as read, its Go
// row headers, and the response framing copied beside the zero-copy row data
// (tags and proof segments). Together they stay under three times size because
// every row carries [ProtocolParams.MerkleProofDepth] proof segments, which
// outweigh its fixed overhead (row struct, pointers, scatter views); see
// TestDownloadReservationBoundsWorstShard. An object GET adds its read buffer
// and the buffers of the connection it holds. Near the max message size the
// bound exceeds the max reservation, so the shrink is a no-op there.
func downloadReservation(size int64) int64 {
	return 3*size + objectReadBuffer(size) + objectConnMemory
}
