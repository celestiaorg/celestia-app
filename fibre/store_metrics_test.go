package fibre

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestObjectGetSlotWait(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	backend := newObjectBackend(&s3ObjectClientStub{getObject: func(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
		return nil, ErrStoreNotFound
	}}, objectNamespace{Bucket: "bucket"})
	metrics, err := newServerMetrics(provider.Meter("test"), newOccupancy(unlimitedBudget))
	require.NoError(t, err)
	backend.metrics = metrics
	const wait = 250 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		backend.gets = make(chan struct{}, 1)
		backend.gets <- struct{}{}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := backend.Get(ctx, Commitment{}, []byte{1})
		require.ErrorIs(t, err, context.Canceled)

		// Hold the only slot until the second request has waited on it.
		time.AfterFunc(wait, func() { <-backend.gets })
		_, err = backend.Get(t.Context(), Commitment{}, []byte{1})
		require.ErrorIs(t, err, ErrStoreNotFound)
	})

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == "fibre.server.backend.get.slot_wait" {
				points := m.Data.(metricdata.Histogram[float64]).DataPoints
				require.Len(t, points, 1)
				require.Equal(t, uint64(1), points[0].Count)
				require.InDelta(t, wait.Seconds(), points[0].Sum, 1e-9)
				return
			}
		}
	}
	t.Fatal("missing GET slot wait histogram")
}

func TestBackendGetMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	metrics, err := newServerMetrics(provider.Meter("test"), newOccupancy(unlimitedBudget))
	require.NoError(t, err)
	done := metrics.observeBackendGet(t.Context(), storageBackendObject)
	source := io.MultiReader(bytes.NewBufferString("data"), iotest.ErrReader(context.DeadlineExceeded))
	data, err := io.ReadAll(metrics.backendReader(t.Context(), storageBackendObject, source))
	require.Equal(t, "data", string(data))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	done(err)

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	seen := 0
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch m.Name {
			case "fibre.server.backend.get.duration":
				points := m.Data.(metricdata.Histogram[float64]).DataPoints
				require.Len(t, points, 1)
				require.Equal(t, uint64(1), points[0].Count)
				require.Positive(t, points[0].Sum)
				require.Equal(t, attribute.NewSet(attribute.String("backend", "object"), attribute.String("outcome", "timeout")), points[0].Attributes)
			case "fibre.server.backend.get.in_flight", "fibre.server.backend.get.bytes":
				points := m.Data.(metricdata.Sum[int64]).DataPoints
				require.Len(t, points, 1)
				want := int64(0)
				if m.Name == "fibre.server.backend.get.bytes" {
					want = 4
				}
				require.Equal(t, want, points[0].Value)
				require.Equal(t, attribute.NewSet(attribute.String("backend", "object")), points[0].Attributes)
			default:
				continue
			}
			seen++
		}
	}
	require.Equal(t, 3, seen)
}

// TestServerDurationBucketsCoverObjectTimeout checks that every histogram
// enclosing a shard store operation can resolve latencies up to two default
// object request timeouts instead of collapsing them into the overflow bucket.
func TestServerDurationBucketsCoverObjectTimeout(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	metrics, err := newServerMetrics(provider.Meter("test"), newOccupancy(unlimitedBudget))
	require.NoError(t, err)
	metrics.observeBackendGet(t.Context(), storageBackendObject)(nil)
	metrics.observeUploadShard(t.Context())(0, nil)
	metrics.observeDownloadShard(t.Context())(0, nil)
	metrics.observeStoreOp(t.Context(), metrics.storePutDuration, time.Now(), true)
	metrics.observeStoreOp(t.Context(), metrics.storeGetDuration, time.Now(), true)

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	bounds := make(map[string][]float64)
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && len(h.DataPoints) > 0 {
				bounds[m.Name] = h.DataPoints[0].Bounds
			}
		}
	}
	for _, name := range []string{
		"fibre.server.upload_shard.duration",
		"fibre.server.download_shard.duration",
		"fibre.server.store.put.duration",
		"fibre.server.store.get.duration",
		"fibre.server.backend.get.duration",
	} {
		b := bounds[name]
		require.NotEmpty(t, b, name)
		// A failed Put may follow the payload write with a cleanup Delete under
		// a second request timeout.
		require.GreaterOrEqual(t, b[len(b)-1], 2*defaultObjectRequestTimeout.Seconds(), name)
	}
}

func TestStoreBackendMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	require.NoError(t, registerStoreBackendMetric(provider.Meter("test"), storageBackendLocal, true))

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "fibre.server.store.backend" {
				continue
			}
			points := m.Data.(metricdata.Gauge[int64]).DataPoints
			require.Len(t, points, 1)
			require.Equal(t, int64(1), points[0].Value)
			require.Equal(t, attribute.NewSet(
				attribute.String("backend", "local"),
				attribute.Bool("object_configured", true),
			), points[0].Attributes)
			return
		}
	}
	t.Fatal("store backend metric not found")
}

func TestBackendGetOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		err           error
	}{
		{"success", "success", nil},
		{"missing", "not_found", ErrStoreNotFound},
		{"deadline", "timeout", context.DeadlineExceeded},
		{"network timeout", "timeout", &net.OpError{Err: os.ErrDeadlineExceeded}},
		{"canceled", "canceled", context.Canceled},
		{"slow down", "throttled", &smithy.GenericAPIError{Code: "SlowDown"}},
		{"429", "throttled", &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusTooManyRequests}},
			Err:      errors.New("too many requests"),
		}},
		{"other", "error", errors.New("arbitrary error text")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.err
			if err != nil {
				err = fmt.Errorf("wrapped: %w", err)
			}
			require.Equal(t, tc.outcome, backendGetOutcome(err))
		})
	}
}

func TestBackendMetricsDisabled(t *testing.T) {
	disabled, err := newServerMetrics(noop.NewMeterProvider().Meter("test"), newOccupancy(unlimitedBudget))
	require.NoError(t, err)
	for _, metrics := range []*serverMetrics{nil, disabled} {
		r := bytes.NewReader([]byte("data"))
		require.Same(t, r, metrics.backendReader(t.Context(), storageBackendLocal, r))
		metrics.observeBackendGet(t.Context(), storageBackendLocal)(nil)
	}
}

func TestRoutedStorageMetricsPrimaryOnly(t *testing.T) {
	for _, objectPrimary := range []bool{false, true} {
		local, object := &localBackend{}, &objectBackend{}
		primary, secondary := shardBackend(local), shardBackend(object)
		if objectPrimary {
			primary, secondary = secondary, primary
		}
		metrics := &serverMetrics{}
		newRoutedStorage(primary, secondary).setMetrics(metrics)
		if objectPrimary {
			require.Same(t, metrics, object.metrics)
			require.Nil(t, local.metrics)
		} else {
			require.Same(t, metrics, local.metrics)
			require.Nil(t, object.metrics)
		}
	}
}
