package abci

import (
	"context"
	"io"
	"net"
	"testing"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	db "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/server"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	"github.com/stretchr/testify/require"
	abciv1 "github.com/tendermint/tendermint/abci/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// infoServer is an embedded ABCI v1 app whose Info reports appVersion.
type infoServer struct {
	abciv1.UnimplementedABCIApplicationServer
	appVersion uint64
}

func (s *infoServer) Info(context.Context, *abciv1.RequestInfo) (*abciv1.ResponseInfo, error) {
	return &abciv1.ResponseInfo{AppVersion: s.appVersion}, nil
}

// newInfoConn returns a connection to an in-memory embedded app whose Info
// reports appVersion.
func newInfoConn(t *testing.T, appVersion uint64) *grpc.ClientConn {
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	abciv1.RegisterABCIApplicationServer(srv, &infoServer{appVersion: appVersion})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// TestSyncAppVersionSwitchesFromEmbeddedToNative verifies that the multiplexer
// starts the native app when the embedded app has committed a newer app version.
func TestSyncAppVersionSwitchesFromEmbeddedToNative(t *testing.T) {
	native := &fakeApp{infoAppVersion: 3}
	svrCtx := server.NewDefaultContext()
	svrCtx.Config.RootDir = t.TempDir()

	m := newActivationTestMultiplexer(nil, 1)
	m.nativeApp = nil
	m.svrCtx = svrCtx
	m.appCreator = func(log.Logger, db.DB, io.Writer, servertypes.AppOptions) servertypes.Application {
		return native
	}
	m.started = true
	m.activeVersion = m.versions[0]
	m.conn = newInfoConn(t, 3)

	require.NoError(t, m.syncAppVersion())
	require.Equal(t, uint64(3), m.appVersion)
	require.Equal(t, uint64(3), m.nextAppVersion)
	require.Same(t, native, m.nativeApp)

	_, err := m.FinalizeBlock(context.Background(), &abci.RequestFinalizeBlock{Height: 2})
	require.NoError(t, err)
	require.Equal(t, 1, native.finalizeCalls, "the next block must be routed to the native app")
}

func TestSyncAppVersionWithNativeApp(t *testing.T) {
	testCases := []struct {
		name           string
		appVersion     uint64
		infoAppVersion uint64
		want           uint64
	}{
		{name: "newer committed version", appVersion: 3, infoAppVersion: 4, want: 4},
		{name: "same committed version", appVersion: 3, infoAppVersion: 3, want: 3},
		{name: "older committed version", appVersion: 4, infoAppVersion: 3, want: 4},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			native := &fakeApp{infoAppVersion: tc.infoAppVersion}
			m := newActivationTestMultiplexer(native, tc.appVersion)

			require.NoError(t, m.syncAppVersion())
			require.Equal(t, tc.want, m.appVersion)
			require.Equal(t, tc.want, m.nextAppVersion)
			require.Same(t, native, m.nativeApp)
		})
	}
}

// TestSyncAppVersionKeepsPreviousInfo verifies that after a restart right
// after the last block of an embedded app, Info is answered with that app's
// answer until the next app commits a block.
func TestSyncAppVersionKeepsPreviousInfo(t *testing.T) {
	testCases := []struct {
		name string
		// infoAppVersion is the app version that the previous app reports.
		infoAppVersion uint64
		setup          func(m *Multiplexer)
	}{
		{name: "app state is ahead of CometBFT state", infoAppVersion: 4, setup: func(*Multiplexer) {}},
		{name: "started with the previous app", infoAppVersion: 4, setup: func(m *Multiplexer) {
			m.appVersion, m.nextAppVersion = 4, 4
			m.StartWithPreviousApp(3)
		}},
		{name: "previous app reports its own version", infoAppVersion: 3, setup: func(m *Multiplexer) {
			m.appVersion, m.nextAppVersion = 4, 4
			m.StartWithPreviousApp(3)
		}},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			native := &freshApp{}
			m := newSwitchTestMultiplexer(t, &upgradingServer{info: &abci.ResponseInfo{
				AppVersion: tc.infoAppVersion, LastBlockHeight: 100, LastBlockAppHash: []byte("v3-app-hash"),
			}}, native)
			tc.setup(m)
			m.nativeApp = nil
			m.svrCtx = server.NewDefaultContext()
			m.svrCtx.Config.RootDir = t.TempDir()
			m.appCreator = func(log.Logger, db.DB, io.Writer, servertypes.AppOptions) servertypes.Application {
				return native
			}

			require.NoError(t, m.syncAppVersion())
			require.Equal(t, uint64(4), m.appVersion)
			require.Equal(t, uint64(4), m.nextAppVersion)
			info, err := m.Info(t.Context(), &abci.RequestInfo{})
			require.NoError(t, err)
			require.Equal(t, int64(100), info.LastBlockHeight)
			require.Equal(t, []byte("v3-app-hash"), info.LastBlockAppHash)
			require.Zero(t, native.infoCalls.Load(), "Info must not reach the next app before it commits")

			_, err = m.FinalizeBlock(t.Context(), &abci.RequestFinalizeBlock{Height: 101})
			require.NoError(t, err)
			_, err = m.Commit(t.Context(), &abci.RequestCommit{})
			require.NoError(t, err)
			info, err = m.Info(t.Context(), &abci.RequestInfo{})
			require.NoError(t, err)
			require.Equal(t, int64(101), info.LastBlockHeight)
		})
	}
}

// TestGetAppBeforeCometNodeExists verifies that a switch to the native app
// does not start the gRPC and API servers while the comet node is still being
// created, as when its handshake replays the upgrade block.
func TestGetAppBeforeCometNodeExists(t *testing.T) {
	native := &fakeApp{}
	m := newActivationTestMultiplexer(nil, 3)
	m.nativeApp = nil
	m.svrCtx = server.NewDefaultContext()
	m.svrCtx.Config.RootDir = t.TempDir()
	m.svrCfg.GRPC.Enable = true
	m.svrCfg.API.Enable = true
	m.appCreator = func(log.Logger, db.DB, io.Writer, servertypes.AppOptions) servertypes.Application {
		return native
	}

	require.NotPanics(t, func() {
		app, err := m.getApp()
		require.NoError(t, err)
		require.Same(t, native, app)
	})
}
