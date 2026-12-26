package fibre

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	fibregrpc "github.com/celestiaorg/celestia-app/v13/fibre/internal/grpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	metricOutcomeSuccess   = "success"
	metricOutcomeNotFound  = "not_found"
	metricOutcomeTimeout   = "timeout"
	metricOutcomeCanceled  = "canceled"
	metricOutcomeThrottled = "throttled"
	metricOutcomeError     = "error"
)

// storeDurationBuckets are the boundaries, in seconds, shared by the
// histograms that enclose a shard store operation: the UploadShard and
// DownloadShard RPCs, the store Put/Get wrappers and the backend GET. In
// object mode each backend call is bounded by object_storage.request_timeout
// (30s default). The buckets reach past that timeout to 60s so requests that
// time out do not collapse into the overflow bucket.
var storeDurationBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// serverMetrics holds OTel metric instruments for the Fibre [Server].
type serverMetrics struct {
	// UploadShard RPC
	uploadShardInFlight metric.Int64UpDownCounter
	uploadShardDuration metric.Float64Histogram
	uploadShardBytes    metric.Int64Counter
	uploadShardRejected metric.Int64Counter
	uploadShardDupeHits metric.Int64Counter
	// uploadShardLastSuccess is the Unix time in seconds of the last
	// successful UploadShard RPC, or zero before the first one.
	uploadShardLastSuccess atomic.Int64

	// requestRejected counts requests rejected by memory admission.
	requestRejected metric.Int64Counter

	// DownloadShard RPC
	downloadShardInFlight metric.Int64UpDownCounter
	downloadShardDuration metric.Float64Histogram
	downloadShardBytes    metric.Int64Counter

	// packedShards records how many shards each packed object holds, i.e. the
	// S3 PUT request reduction factor when object_storage.shards_per_object > 1.
	packedShards metric.Int64Histogram

	// Store operations
	storePutDuration   metric.Float64Histogram
	storeGetDuration   metric.Float64Histogram
	backendGetSlotWait metric.Float64Histogram
	backendGetDuration metric.Float64Histogram
	backendGetInFlight metric.Int64UpDownCounter
	backendGetBytes    metric.Int64Counter

	// Signing
	signDuration metric.Float64Histogram

	// Prune
	pruneEntries  metric.Int64Counter
	pruneDuration metric.Float64Histogram

	// Transport
	acceptTotal metric.Int64Counter
}

func newServerMetrics(m metric.Meter, occ *occupancy) (*serverMetrics, error) {
	var (
		sm  serverMetrics
		err error
	)

	// UploadShard RPC metrics
	sm.uploadShardInFlight, err = m.Int64UpDownCounter("fibre.server.upload_shard.in_flight",
		metric.WithDescription("Number of UploadShard RPCs currently being handled"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating upload_shard in_flight counter: %w", err)
	}

	sm.uploadShardDuration, err = m.Float64Histogram("fibre.server.upload_shard.duration",
		metric.WithDescription("Duration of UploadShard RPCs in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating upload_shard duration histogram: %w", err)
	}

	sm.uploadShardBytes, err = m.Int64Counter("fibre.server.upload_shard.bytes",
		metric.WithDescription("Total shard row bytes stored via UploadShard RPCs"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating upload_shard bytes counter: %w", err)
	}

	sm.uploadShardRejected, err = m.Int64Counter("fibre.server.upload_shard.rejected",
		metric.WithDescription("UploadShard RPCs rejected by the storage limiter or busy shard writes, by reason (budget_exceeded, writes_busy)"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating upload_shard rejected counter: %w", err)
	}

	sm.requestRejected, err = m.Int64Counter("fibre.server.request.rejected",
		metric.WithDescription("gRPC requests rejected by memory admission, by method and reason"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating request rejected counter: %w", err)
	}

	sm.uploadShardDupeHits, err = m.Int64Counter("fibre.server.upload_shard.dupe_hits",
		metric.WithDescription("UploadShard RPCs that skipped storing because the shard was already stored, by detection stage"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating upload_shard dupe_hits counter: %w", err)
	}

	if _, err := m.Int64ObservableGauge("fibre.server.upload_shard.last_success_timestamp",
		metric.WithDescription("Unix time of the last successful UploadShard RPC; not reported before the first one"),
		metric.WithUnit("s"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			if ts := sm.uploadShardLastSuccess.Load(); ts > 0 {
				o.Observe(ts)
			}
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("creating upload_shard last_success_timestamp gauge: %w", err)
	}

	if _, err := m.Int64ObservableGauge("fibre.server.upload_shard.occupancy_bytes",
		metric.WithDescription("Shard bytes tracked by the storage limiter: on-disk plus in-flight reserved"),
		metric.WithUnit("By"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(occ.usage())
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("creating upload_shard occupancy_bytes gauge: %w", err)
	}

	if _, err := m.Int64ObservableGauge("fibre.server.upload_shard.budget_bytes",
		metric.WithDescription("Current per-node storage budget of the limiter; negative means no limit"),
		metric.WithUnit("By"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(occ.budgetBytes())
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("creating upload_shard budget_bytes gauge: %w", err)
	}

	// DownloadShard RPC metrics
	sm.downloadShardInFlight, err = m.Int64UpDownCounter("fibre.server.download_shard.in_flight",
		metric.WithDescription("Number of DownloadShard RPCs currently being handled"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating download_shard in_flight counter: %w", err)
	}

	sm.downloadShardDuration, err = m.Float64Histogram("fibre.server.download_shard.duration",
		metric.WithDescription("Duration of DownloadShard RPCs in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating download_shard duration histogram: %w", err)
	}

	sm.downloadShardBytes, err = m.Int64Counter("fibre.server.download_shard.bytes",
		metric.WithDescription("Total bytes sent via DownloadShard RPCs"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating download_shard bytes counter: %w", err)
	}

	sm.packedShards, err = m.Int64Histogram("fibre.server.storage.packed.shards",
		metric.WithDescription("Shards packed into one S3 object"),
		metric.WithExplicitBucketBoundaries(1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024),
	)
	if err != nil {
		return nil, fmt.Errorf("creating packed shards histogram: %w", err)
	}

	// Store operation metrics
	sm.storePutDuration, err = m.Float64Histogram("fibre.server.store.put.duration",
		metric.WithDescription("Duration of store Put operations in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating store put duration histogram: %w", err)
	}

	sm.storeGetDuration, err = m.Float64Histogram("fibre.server.store.get.duration",
		metric.WithDescription("Duration of store Get operations in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating store get duration histogram: %w", err)
	}

	sm.backendGetSlotWait, err = m.Float64Histogram("fibre.server.backend.get.slot_wait",
		metric.WithDescription("Time spent waiting for an object storage GET slot before admission"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating backend get slot wait histogram: %w", err)
	}
	sm.backendGetDuration, err = m.Float64Histogram("fibre.server.backend.get.duration",
		metric.WithDescription("Duration of backend GET calls through payload reading, decoding and closing"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(storeDurationBuckets...),
	)
	if err != nil {
		return nil, fmt.Errorf("creating backend get duration histogram: %w", err)
	}
	sm.backendGetInFlight, err = m.Int64UpDownCounter("fibre.server.backend.get.in_flight",
		metric.WithDescription("Number of backend GET calls in progress"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating backend get in_flight counter: %w", err)
	}
	sm.backendGetBytes, err = m.Int64Counter("fibre.server.backend.get.bytes",
		metric.WithDescription("Encoded bytes consumed from backend payload readers, including partial failures and buffered reads"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating backend get bytes counter: %w", err)
	}

	// Signing metrics
	sm.signDuration, err = m.Float64Histogram("fibre.server.sign.duration",
		metric.WithDescription("Duration of payment promise signing in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1),
	)
	if err != nil {
		return nil, fmt.Errorf("creating sign duration histogram: %w", err)
	}

	// Prune metrics
	sm.pruneEntries, err = m.Int64Counter("fibre.server.prune.entries",
		metric.WithDescription("Total entries pruned"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating prune entries counter: %w", err)
	}

	sm.pruneDuration, err = m.Float64Histogram("fibre.server.prune.duration",
		metric.WithDescription("Duration of prune cycles in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.001, 0.01, 0.05, 0.1, 0.5, 1, 5, 10),
	)
	if err != nil {
		return nil, fmt.Errorf("creating prune duration histogram: %w", err)
	}

	// Transport metrics
	sm.acceptTotal, err = m.Int64Counter("fibre.server.accepts",
		metric.WithDescription("Accepted connections by transport mode (plaintext or tls)"),
	)
	if err != nil {
		return nil, fmt.Errorf("creating accept total counter: %w", err)
	}

	return &sm, nil
}

func registerStoreBackendMetric(m metric.Meter, backend string, objectConfigured bool) error {
	_, err := m.Int64ObservableGauge("fibre.server.store.backend",
		metric.WithDescription("Configured primary shard storage backend"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(1, metric.WithAttributes(
				attribute.String("backend", backend),
				attribute.Bool("object_configured", objectConfigured),
			))
			return nil
		}),
	)
	if err != nil {
		return fmt.Errorf("creating store backend gauge: %w", err)
	}
	return nil
}

// observeAccept records an accepted connection by transport mode. Call it from
// the grpc server credentials via [fibregrpc.WithAcceptObserver]. Under
// force-TLS every accept is reported as TLS.
func (m *serverMetrics) observeAccept(mode string) {
	m.acceptTotal.Add(context.Background(), 1, metric.WithAttributes(attribute.String("mode", mode)))
}

// observeUploadShard records in-flight increment and returns a function that records
// duration and decrements in-flight. Call the returned function in a defer.
func (m *serverMetrics) observeUploadShard(ctx context.Context) (done func(uploadSize int64, err error)) {
	start := time.Now()
	m.uploadShardInFlight.Add(ctx, 1)
	return func(uploadSize int64, err error) {
		m.uploadShardInFlight.Add(ctx, -1)
		if err == nil {
			m.uploadShardLastSuccess.Store(time.Now().Unix())
		}
		attrs := []attribute.KeyValue{attribute.Bool("success", err == nil)}
		if uploadSize > 0 {
			attrs = append(attrs, attribute.Int64("upload_size", sizeBucket(uploadSize)))
		}
		m.uploadShardDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
	}
}

// observeDownloadShard records in-flight increment and returns a function that records
// duration and decrements in-flight. Call the returned function in a defer.
func (m *serverMetrics) observeDownloadShard(ctx context.Context) (done func(shardSize int64, err error)) {
	start := time.Now()
	m.downloadShardInFlight.Add(ctx, 1)
	return func(shardSize int64, err error) {
		m.downloadShardInFlight.Add(ctx, -1)
		attrs := []attribute.KeyValue{attribute.Bool("success", err == nil)}
		if shardSize > 0 {
			attrs = append(attrs, attribute.Int64("shard_size", sizeBucket(shardSize)))
		}
		m.downloadShardDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
	}
}

// observeStoreOp records store operation duration.
func (m *serverMetrics) observeStoreOp(ctx context.Context, h metric.Float64Histogram, start time.Time, success bool) {
	h.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.Bool("success", success)))
}

func (m *serverMetrics) observeBackendGet(ctx context.Context, backend string) func(error) {
	if m == nil || (!m.backendGetDuration.Enabled(ctx) && !m.backendGetInFlight.Enabled(ctx)) {
		return func(error) {}
	}
	start := time.Now()
	attrs := metric.WithAttributes(attribute.String("backend", backend))
	m.backendGetInFlight.Add(ctx, 1, attrs)
	return func(err error) {
		m.backendGetInFlight.Add(ctx, -1, attrs)
		m.backendGetDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
			attribute.String("backend", backend), attribute.String("outcome", backendGetOutcome(err)),
		))
	}
}

func backendGetOutcome(err error) string {
	var timeout net.Error
	var response interface{ HTTPStatusCode() int }
	switch {
	case err == nil:
		return metricOutcomeSuccess
	case errors.Is(err, ErrStoreNotFound):
		return metricOutcomeNotFound
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return metricOutcomeTimeout
	case errors.Is(err, context.Canceled):
		return metricOutcomeCanceled
	case (retry.ThrottleErrorCode{Codes: retry.DefaultThrottleErrorCodes}).IsErrorThrottle(err) == aws.TrueTernary,
		errors.As(err, &response) && response.HTTPStatusCode() == http.StatusTooManyRequests:
		return metricOutcomeThrottled
	default:
		return metricOutcomeError
	}
}

func (m *serverMetrics) backendReader(ctx context.Context, backend string, r io.Reader) io.Reader {
	if m == nil || !m.backendGetBytes.Enabled(ctx) {
		return r
	}
	return &backendMetricReader{
		Reader: r,
		ctx:    ctx,
		bytes:  m.backendGetBytes,
		attrs:  metric.WithAttributes(attribute.String("backend", backend)),
	}
}

type backendMetricReader struct {
	io.Reader
	ctx   context.Context
	bytes metric.Int64Counter
	attrs metric.MeasurementOption
}

func (r *backendMetricReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.bytes.Add(r.ctx, int64(n), r.attrs)
	}
	return n, err
}

// observeSign records signing duration.
func (m *serverMetrics) observeSign(ctx context.Context, start time.Time, success bool) {
	m.signDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.Bool("success", success)))
}

// observePrune records prune cycle duration and entries pruned.
func (m *serverMetrics) observePrune(ctx context.Context, start time.Time, pruned int, err error) {
	m.pruneDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.Bool("success", err == nil)))
	if pruned > 0 {
		m.pruneEntries.Add(ctx, int64(pruned))
	}
}

// registerGRPCMetrics registers gauges and counters over srv's admission and
// connection limiters.
func registerGRPCMetrics(m metric.Meter, srv *fibregrpc.Server) error {
	reserved, err := m.Int64ObservableGauge("fibre.server.request.reserved_bytes",
		metric.WithDescription("Request bytes reserved against the memory budget"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return fmt.Errorf("creating request reserved_bytes gauge: %w", err)
	}
	waiting, err := m.Int64ObservableGauge("fibre.server.request.admission.waiting",
		metric.WithDescription("Requests waiting for memory budget"),
	)
	if err != nil {
		return fmt.Errorf("creating request admission waiting gauge: %w", err)
	}
	open, err := m.Int64ObservableGauge("fibre.server.connections.open",
		metric.WithDescription("Open gRPC connections"),
	)
	if err != nil {
		return fmt.Errorf("creating connections open gauge: %w", err)
	}
	rejected, err := m.Int64ObservableCounter("fibre.server.connections.rejected",
		metric.WithDescription("Connections rejected by the connection limits, by reason (global, per_ip)"),
	)
	if err != nil {
		return fmt.Errorf("creating connections rejected counter: %w", err)
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := srv.Stats()
		o.ObserveInt64(reserved, st.ReservedBytes)
		o.ObserveInt64(waiting, st.WaitingRequests)
		o.ObserveInt64(open, st.OpenConns)
		o.ObserveInt64(rejected, st.RejectedGlobal, metric.WithAttributes(attribute.String("reason", "global")))
		o.ObserveInt64(rejected, st.RejectedPerIP, metric.WithAttributes(attribute.String("reason", "per_ip")))
		return nil
	}, reserved, waiting, open, rejected)
	if err != nil {
		return fmt.Errorf("registering gRPC limiter metrics: %w", err)
	}
	return nil
}
