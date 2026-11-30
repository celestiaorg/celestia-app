package version

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/log"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
)

func TestReporterEnvironmentIsolation(t *testing.T) {
	const childEndpoint = "CELESTIA_VERSION_TEST_ENDPOINT"
	const childRoots = "CELESTIA_VERSION_TEST_ROOTS"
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
		require.NoError(t, run(ctx, config{endpoint, time.Millisecond}, "test-chain", func() (*ctypes.ResultStatus, error) {
			checks++
			if checks > 1 {
				cancel()
				return nil, nil
			}
			return activeStatus(), nil
		}, log.NewNopLogger()))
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
