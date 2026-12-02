package version

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"cosmossdk.io/log"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	sdkversion "github.com/cosmos/cosmos-sdk/version"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"golang.org/x/net/http/httpguts"
)

const (
	defaultInterval = time.Hour
	exportTimeout   = 5 * time.Second
)

type config struct {
	endpoint string
	interval time.Duration
	headers  map[string]string
}

func (c config) validate() error {
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return fmt.Errorf("invalid version-reporting endpoint: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("version-reporting endpoint must be an HTTP(S) base URL without credentials, query, or fragment")
	}
	if c.interval <= 0 {
		return fmt.Errorf("version-reporting interval must be positive")
	}
	if len(c.headers) > 0 && u.Scheme != "https" {
		return errors.New("version-reporting headers require an HTTPS endpoint")
	}
	for name, value := range c.headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			// A malformed name or value may contain credentials; do not echo it.
			return errors.New("invalid version-reporting HTTP header")
		}
	}
	return nil
}

// run checks eligibility before exporting anything, including empty requests.
func run(ctx context.Context, cfg config, chainID string, status func() (*ctypes.ResultStatus, error), logger log.Logger) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	endpoint, err := url.JoinPath(cfg.endpoint, "v1/metrics")
	if err != nil {
		return err
	}
	opts := []otlpmetrichttp.Option{
		otlpmetrichttp.WithEndpointURL(endpoint),
		otlpmetrichttp.WithTimeout(exportTimeout),
		// Do not send the operator's general telemetry credentials to this collector.
		// A nil TLS config uses system trust roots without a client certificate.
		otlpmetrichttp.WithHeaders(cfg.headers),
		otlpmetrichttp.WithTLSClientConfig(nil),
		// The next periodic report is the retry; do not queue stale reports.
		otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
	}
	if len(cfg.headers) > 0 {
		opts = append(opts, otlpmetrichttp.WithHTTPClient(&http.Client{
			Timeout: exportTimeout,
			// Even same-host redirects can disclose credentials to another path
			// or downgrade to HTTP. Report directly to the configured endpoint.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}))
	}
	exporter, err := otlpmetrichttp.New(ctx, opts...)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), exportTimeout)
		defer cancel()
		if err := exporter.Shutdown(shutdownCtx); err != nil {
			logger.Warn("version exporter shutdown failed", "err", err)
		}
	}()

	report := func() error {
		s, err := status()
		if err != nil {
			return err
		}
		if s == nil || s.SyncInfo.CatchingUp || s.ValidatorInfo.VotingPower <= 0 || len(s.ValidatorInfo.Address) == 0 {
			return nil
		}
		labels := attribute.NewSet(
			attribute.String("chain_id", chainID),
			attribute.String("consensus_address", s.ValidatorInfo.Address.String()),
			attribute.String("version", sdkversion.Version),
			attribute.String("commit", sdkversion.Commit),
		)
		now := time.Now()
		// Construct only the intended metrics. MeterProvider.WithResource merges
		// OTEL_RESOURCE_ATTRIBUTES even when given an explicit resource.
		data := metricdata.ResourceMetrics{
			Resource: resource.NewSchemaless(attribute.String("service.name", "celestia-app-version")),
			ScopeMetrics: []metricdata.ScopeMetrics{{
				Scope: instrumentation.Scope{Name: "celestia-app/version"},
				Metrics: []metricdata.Metrics{
					{Name: "celestia_validator_build_info", Data: metricdata.Gauge[int64]{
						DataPoints: []metricdata.DataPoint[int64]{{Attributes: labels, Time: now, Value: 1}},
					}},
					{Name: "celestia_validator_report_timestamp_seconds", Data: metricdata.Gauge[int64]{
						DataPoints: []metricdata.DataPoint[int64]{{Attributes: labels, Time: now, Value: now.Unix()}},
					}},
				},
			}},
		}
		exportCtx, cancel := context.WithTimeout(ctx, exportTimeout)
		defer cancel()
		err = exporter.Export(exportCtx, &data)
		if err != nil && len(cfg.headers) > 0 {
			// Export errors can include a collector response that echoes credentials.
			return errors.New("authenticated version export failed; check collector authentication and availability")
		}
		return err
	}

	ticker := time.NewTicker(cfg.interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := report(); err != nil && ctx.Err() == nil {
			logger.Warn("version report failed; will retry next interval", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}
