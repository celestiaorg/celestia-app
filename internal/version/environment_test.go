package version

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cosmossdk.io/log"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
)

const (
	childEndpoint = "CELESTIA_VERSION_TEST_ENDPOINT"
	childRoots    = "CELESTIA_VERSION_TEST_ROOTS"
	childHeaders  = "CELESTIA_VERSION_TEST_HEADERS"
)

func TestReporterEnvironmentIsolation(t *testing.T) {
	if endpoint := os.Getenv(childEndpoint); endpoint != "" {
		if path := os.Getenv(childRoots); path != "" {
			cert, err := os.ReadFile(path)
			require.NoError(t, err)
			roots := x509.NewCertPool()
			require.True(t, roots.AppendCertsFromPEM(cert))
			t.Setenv("GODEBUG", os.Getenv("GODEBUG")+",x509usefallbackroots=1")
			x509.SetFallbackRoots(roots)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		checks := 0
		v := viper.New()
		v.Set("version-reporting.endpoint", endpoint)
		v.Set("version-reporting.interval", "1ms")
		if text := os.Getenv(childHeaders); text != "" {
			var headers map[string]string
			require.NoError(t, json.Unmarshal([]byte(text), &headers))
			v.Set("version-reporting.headers", headers)
		}
		cfg, err := readConfig(v)
		require.NoError(t, err)
		require.NoError(t, run(ctx, cfg, "test-chain", func() (*ctypes.ResultStatus, error) {
			checks++
			if checks > 1 {
				cancel()
				return nil, nil
			}
			return activeStatus(), nil
		}, log.NewLogger(os.Stdout)))
		return
	}

	for _, prefix := range []string{"OTEL_EXPORTER_OTLP_", "OTEL_EXPORTER_OTLP_METRICS_"} {
		for _, transport := range []string{"http", "http-with-tls-env", "https", "https-client-auth"} {
			t.Run(prefix+transport, func(t *testing.T) {
				t.Setenv(prefix+"HEADERS", "Authorization=Bearer synthetic-test-token")
				t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "host.name=private-validator,private.attribute=secret")
				t.Setenv("OTEL_SERVICE_NAME", "private-service")
				type received struct {
					report      *collectormetrics.ExportMetricsServiceRequest
					auth        string
					clientCerts int
				}
				reports := make(chan received, 1)
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got := received{report: decodeReport(t, r), auth: r.Header.Get("Authorization")}
					if r.TLS != nil {
						got.clientCerts = len(r.TLS.PeerCertificates)
					}
					reports <- got
					w.Header().Set("Content-Type", "application/x-protobuf")
				}))
				if strings.HasPrefix(transport, "https") {
					server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert}
					server.StartTLS()
					// Override default trust roots in the child process only, using
					// Go's portable fallback mechanism rather than OS-specific stores.
					t.Setenv(childRoots, writeTestPEM(t, "CERTIFICATE", server.Certificate().Raw))
				} else {
					server.Start()
				}
				defer server.Close()
				if transport != "http" {
					cert, key := unrelatedCollectorCertificate(t)
					if transport != "https-client-auth" {
						t.Setenv(prefix+"CERTIFICATE", cert)
					}
					t.Setenv(prefix+"CLIENT_CERTIFICATE", cert)
					t.Setenv(prefix+"CLIENT_KEY", key)
				}
				t.Setenv(childEndpoint, server.URL)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReporterEnvironmentIsolation$", "-test.count=1")
				output, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", output)
				select {
				case got := <-reports:
					assert.Empty(t, got.auth, "operator authentication must not reach the version collector")
					assert.Zero(t, got.clientCerts, "operator mTLS identity must not reach the version collector")
					require.Len(t, got.report.ResourceMetrics, 1)
					require.Equal(t, map[string]string{"service.name": "celestia-app-version"},
						stringAttributes(got.report.ResourceMetrics[0].Resource.Attributes))
				default:
					t.Fatalf("report did not reach collector: %s", output)
				}
			})
		}
	}
}

func TestAuthenticatedReports(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name, auth, redirect string
		status               int
	}{
		{name: "bearer", auth: "Bearer explicit-test-token", status: http.StatusOK},
		{name: "basic", auth: "Basic dXNlcjp0ZXN0", status: http.StatusOK},
		{name: "unauthorized", auth: "Bearer explicit-test-token", status: http.StatusUnauthorized},
		{name: "forbidden", auth: "Bearer explicit-test-token", status: http.StatusForbidden},
		{name: "same host redirect", auth: "Bearer explicit-test-token", status: http.StatusTemporaryRedirect, redirect: "/redirect-target"},
		{name: "HTTP downgrade", auth: "Bearer explicit-test-token", status: http.StatusPermanentRedirect, redirect: target.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan http.Header, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/otel/v1/metrics" {
					redirected.Add(1)
					return
				}
				decodeReport(t, r)
				requests <- r.Header.Clone()
				if tc.redirect != "" {
					w.Header().Set("Location", tc.redirect)
				}
				w.WriteHeader(tc.status)
				if tc.status != http.StatusOK {
					// An auth proxy may include the supplied credentials in its error.
					_, _ = w.Write([]byte(tc.auth))
				}
			}))
			defer server.Close()
			t.Setenv(childEndpoint, server.URL+"/otel")
			t.Setenv(childRoots, writeTestPEM(t, "CERTIFICATE", server.Certificate().Raw))
			headers, err := json.Marshal(map[string]string{"Authorization": tc.auth, "X-Api-Key": "explicit-api-key"})
			require.NoError(t, err)
			t.Setenv(childHeaders, string(headers))
			for _, prefix := range []string{"OTEL_EXPORTER_OTLP_", "OTEL_EXPORTER_OTLP_METRICS_"} {
				t.Setenv(prefix+"HEADERS", "Authorization=Bearer unrelated-secret,X-Unrelated=private")
				cert, key := unrelatedCollectorCertificate(t)
				t.Setenv(prefix+"CERTIFICATE", cert)
				t.Setenv(prefix+"CLIENT_CERTIFICATE", cert)
				t.Setenv(prefix+"CLIENT_KEY", key)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestReporterEnvironmentIsolation$", "-test.count=1")
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
			select {
			case got := <-requests:
				require.Equal(t, tc.auth, got.Get("Authorization"))
				require.Equal(t, "explicit-api-key", got.Get("X-Api-Key"))
				require.Empty(t, got.Get("X-Unrelated"))
			default:
				t.Fatal("authenticated report did not reach collector")
			}
			require.NotContains(t, string(output), tc.auth)
			require.NotContains(t, string(output), "explicit-api-key")
			if tc.status != http.StatusOK {
				require.Contains(t, string(output), "authenticated version export failed")
			}
			require.Zero(t, redirected.Load(), "authentication headers must not follow redirects")
		})
	}
}

func unrelatedCollectorCertificate(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	publicKey, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, publicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return writeTestPEM(t, "CERTIFICATE", der), writeTestPEM(t, "PRIVATE KEY", keyDER)
}

func writeTestPEM(t *testing.T, kind string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600))
	return path
}
