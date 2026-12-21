package abci

import (
	"testing"

	"cosmossdk.io/log"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

// childFlags mimics the start flags of an embedded app. Its --address default
// differs from the multiplexer's, so the test fails unless the multiplexer
// passes --address explicitly.
func childFlags() *pflag.FlagSet {
	flags := pflag.NewFlagSet("child", pflag.ContinueOnError)
	flags.String("address", "tcp://0.0.0.0:36658", "")
	flags.String("transport", "", "")
	flags.Bool("with-tendermint", true, "")
	return flags
}

func newAddressTestMultiplexer(t *testing.T, proxyApp, address string, parentArgs ...string) *Multiplexer {
	t.Helper()
	svrCtx := server.NewDefaultContext()
	svrCtx.Viper.Set("proxy_app", proxyApp)
	svrCtx.Viper.Set("address", address)
	parent := pflag.NewFlagSet("start", pflag.ContinueOnError)
	parent.String("address", "tcp://127.0.0.1:36658", "")
	require.NoError(t, parent.Parse(parentArgs))
	return &Multiplexer{svrCtx: svrCtx, logger: log.NewNopLogger(), startFlags: parent}
}

func TestEmbeddedAppListensWhereMultiplexerDials(t *testing.T) {
	testCases := []struct {
		name       string
		proxyApp   string
		address    string
		parentArgs []string
		wantListen string
		wantDial   string
	}{
		{
			name:       "defaults",
			proxyApp:   "tcp://127.0.0.1:36658",
			address:    "tcp://127.0.0.1:36658",
			wantListen: "tcp://127.0.0.1:36658",
			wantDial:   "127.0.0.1:36658",
		},
		{
			name:       "custom loopback port",
			proxyApp:   "tcp://127.0.0.1:46658",
			address:    "tcp://127.0.0.1:46658",
			parentArgs: []string{"--address=tcp://127.0.0.1:46658"},
			wantListen: "tcp://127.0.0.1:46658",
			wantDial:   "127.0.0.1:46658",
		},
		{
			name:       "localhost",
			proxyApp:   "tcp://localhost:36658",
			address:    "tcp://localhost:36658",
			parentArgs: []string{"--address=tcp://localhost:36658"},
			wantListen: "tcp://localhost:36658",
			wantDial:   "localhost:36658",
		},
		{
			name:       "IPv6 loopback",
			proxyApp:   "tcp://[::1]:36658",
			address:    "tcp://[::1]:36658",
			parentArgs: []string{"--address=tcp://[::1]:36658"},
			wantListen: "tcp://[::1]:36658",
			wantDial:   "[::1]:36658",
		},
		{
			name:       "all interfaces is moved to loopback",
			proxyApp:   "tcp://0.0.0.0:36658",
			address:    "tcp://0.0.0.0:36658",
			parentArgs: []string{"--address=tcp://0.0.0.0:36658"},
			wantListen: "tcp://127.0.0.1:36658",
			wantDial:   "127.0.0.1:36658",
		},
		{
			name:       "empty host is moved to loopback",
			proxyApp:   ":36658",
			address:    ":36658",
			parentArgs: []string{"--address=:36658"},
			wantListen: "tcp://127.0.0.1:36658",
			wantDial:   "127.0.0.1:36658",
		},
		{
			name:       "public IP is moved to loopback",
			proxyApp:   "tcp://203.0.113.7:36658",
			address:    "tcp://203.0.113.7:36658",
			parentArgs: []string{"--address=tcp://203.0.113.7:36658"},
			wantListen: "tcp://127.0.0.1:36658",
			wantDial:   "127.0.0.1:36658",
		},
		{
			name:       "unix socket is kept",
			proxyApp:   "unix:///tmp/app.sock",
			address:    "unix:///tmp/app.sock",
			parentArgs: []string{"--address=unix:///tmp/app.sock"},
			wantListen: "unix:///tmp/app.sock",
			wantDial:   "unix:///tmp/app.sock",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			m := newAddressTestMultiplexer(t, tc.proxyApp, tc.address, tc.parentArgs...)
			version := Version{StartArgs: []string{"--with-tendermint=false", "--transport=grpc"}}

			args, err := m.embeddedAppStartArgs(version)
			require.NoError(t, err)
			child := childFlags()
			require.NoError(t, child.Parse(args))
			listen, err := child.GetString("address")
			require.NoError(t, err)
			require.Equal(t, tc.wantListen, listen)

			require.NoError(t, m.initRemoteGrpcConn())
			t.Cleanup(func() { _ = m.conn.Close() })
			require.Equal(t, tc.wantDial, m.conn.Target())
		})
	}
}

func TestEmbeddedAppAddressRejectsInvalidConfig(t *testing.T) {
	testCases := []struct {
		name     string
		proxyApp string
		address  string
	}{
		{name: "client and server differ", proxyApp: "tcp://127.0.0.1:36658", address: "tcp://127.0.0.1:46658"},
		{name: "missing port", proxyApp: "tcp://127.0.0.1", address: "tcp://127.0.0.1"},
		{name: "unsupported scheme", proxyApp: "http://127.0.0.1:36658", address: "http://127.0.0.1:36658"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			m := newAddressTestMultiplexer(t, tc.proxyApp, tc.address)
			_, err := m.embeddedAppStartArgs(Version{StartArgs: []string{"--transport=grpc"}})
			require.Error(t, err)
			require.Error(t, m.initRemoteGrpcConn())
		})
	}
}
