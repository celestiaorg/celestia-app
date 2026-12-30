package abci

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"cosmossdk.io/log"
	"github.com/celestiaorg/celestia-app/v13/app/appdb"
	"github.com/celestiaorg/celestia-app/v13/app/observability"
	versionreport "github.com/celestiaorg/celestia-app/v13/internal/version"
	"github.com/celestiaorg/celestia-app/v13/multiplexer/internal"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/mempool"
	"github.com/cometbft/cometbft/node"
	"github.com/cometbft/cometbft/p2p"
	pvm "github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/proxy"
	"github.com/cometbft/cometbft/rpc/client/local"
	coregrpc "github.com/cometbft/cometbft/rpc/grpc"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/codec"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/cosmos/cosmos-sdk/server/api"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	servergrpc "github.com/cosmos/cosmos-sdk/server/grpc"
	servercmtlog "github.com/cosmos/cosmos-sdk/server/log"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	"github.com/cosmos/cosmos-sdk/telemetry"
	"github.com/cosmos/cosmos-sdk/version"
	"github.com/hashicorp/go-metrics"
	"github.com/spf13/pflag"
	"golang.org/x/net/netutil"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const (
	flagTraceStore = "trace-store"
	flagGRPCOnly   = "grpc-only"
)

// Multiplexer is responsible for managing multiple versions of applications and coordinating their lifecycle.
// It handles version switching between embedded and native applications.
// It manages configuration, connection setup, and cleanup functions for all associated services and resources.
type Multiplexer struct {
	logger log.Logger
	mu     sync.Mutex

	svrCtx *server.Context
	svrCfg serverconfig.Config
	// clientContext is used to configure the different services managed by the multiplexer.
	clientContext client.Context
	// appVersion is the current version application number.
	appVersion uint64
	// nextAppVersion this is updated based on the consensus params every FinalizeBlock.
	nextAppVersion uint64
	// switchInfo is the Info response of the previous app, taken right after it
	// committed the block that switched the app version. Info returns it until
	// the new app commits its first block, because before then the new app has
	// no committed state of its own to answer from. Guarded by mu.
	switchInfo *abci.ResponseInfo
	// switchMu serializes Info calls to an app with the app version switch in
	// Commit, so that an Info call selected for the previous app cannot reach
	// the next app, which serves the same address, before it has committed.
	// Info holds it for reading while it selects and calls the app; Commit
	// holds it for writing while it switches. Take it before mu.
	switchMu sync.RWMutex
	// infoCtx is the context of Info calls to the current app. Commit cancels
	// it before switching so that an Info call stuck on the previous app
	// cannot block the switch. Guarded by mu.
	infoCtx    context.Context
	cancelInfo context.CancelFunc
	// started indicates if there is an embedded app or native app running
	started bool
	// serversEnabled is true after enableGRPCAndAPIServers ran for the native
	// app. Guarded by mu.
	serversEnabled bool
	// appCreator is a function type responsible for creating a new application instance.
	appCreator servertypes.AppCreator
	// nativeApp represents the instance of a native application.
	// the multiplexer either uses this instance, or the version set in activeVersion.
	nativeApp servertypes.Application
	// activeVersion is the currently active embedded version that is running.
	activeVersion Version
	// chainID is required as it needs to be propagated to the ABCI V1 connection.
	chainID string
	// cmNode is the comet node which has been created. A reference is required in order to establish
	// a local connection to it.
	cmNode *node.Node
	// pendingSequencer is cmNode's mempool, which the native app reads in QuerySequence.
	pendingSequencer mempool.PendingSequencer
	// versions is a list of versions which contain all embedded binaries.
	versions Versions
	// startFlags contains the operator flags parsed by Cobra, reused on upgrades.
	startFlags *pflag.FlagSet
	// conn is a grpc client connection and used when creating remote ABCI connections.
	conn *grpc.ClientConn
	// ctx is the context which is passed to the comet, grpc and api server starting functions.
	ctx context.Context
	// g is the errgroup to which the gRPC server, API server, block event listener, and signal handler are added to.
	g *errgroup.Group
	// cancelEmbeddedAppWatcher cancels the watcher goroutine of the currently
	// running embedded app, marking its upcoming exit as operator-initiated.
	// stopEmbeddedApp calls it before interrupting the child process.
	cancelEmbeddedAppWatcher context.CancelFunc
	// traceWriter is the trace writer for the multiplexer.
	traceWriter io.WriteCloser
	// metrics caches the telemetry.Metrics instance to prevent duplicate
	// Prometheus collector registration when enableGRPCAndAPIServers is
	// called more than once (e.g. during a version switch).
	metrics *telemetry.Metrics
}

// NewMultiplexer creates a new Multiplexer.
func NewMultiplexer(svrCtx *server.Context, svrCfg serverconfig.Config, clientCtx client.Context, appCreator servertypes.AppCreator, versions Versions, chainID string, applicationVersion uint64, startFlags *pflag.FlagSet) (*Multiplexer, error) {
	if err := versions.Validate(); err != nil {
		return nil, fmt.Errorf("invalid versions: %w", err)
	}

	mp := &Multiplexer{
		svrCtx:         svrCtx,
		svrCfg:         svrCfg,
		clientContext:  clientCtx,
		appCreator:     appCreator,
		logger:         svrCtx.Logger.With("multiplexer"),
		nativeApp:      nil, // app will be initialized if required by the multiplexer.
		versions:       versions,
		startFlags:     startFlags,
		chainID:        chainID,
		appVersion:     applicationVersion,
		nextAppVersion: applicationVersion,
	}

	return mp, nil
}

// StartWithPreviousApp makes Start run the app of version first, which wrote
// the last committed block, and switch to the version passed to NewMultiplexer
// once it has answered Info. Until the next app commits a block, only the
// previous app can answer Info; see Commit.
func (m *Multiplexer) StartWithPreviousApp(version uint64) {
	m.appVersion = version
}

// isNativeApp checks if the native application is currently running.
func (m *Multiplexer) isNativeApp() bool {
	return m.nativeApp != nil
}

// isEmbeddedApp checks if an embedded application is currently running.
func (m *Multiplexer) isEmbeddedApp() bool {
	return !m.isNativeApp()
}

// isGrpcOnly checks if the GRPC-only mode is enabled using the configuration flag.
func (m *Multiplexer) isGrpcOnly() bool {
	return m.svrCtx.Viper.GetBool(flagGRPCOnly)
}

func (m *Multiplexer) Start() error {
	m.g, m.ctx = getCtx(m.svrCtx)

	emitServerInfoMetrics()

	// startApp starts the underlying application, either native or embedded.
	if err := m.startApp(); err != nil {
		return err
	}

	if err := m.syncAppVersion(); err != nil {
		return err
	}

	if m.isGrpcOnly() {
		m.logger.Info("starting node in gRPC only mode; CometBFT is disabled")
		m.svrCfg.GRPC.Enable = true
	} else {
		m.logger.Info("starting comet node")
		if err := m.startCmtNode(); err != nil {
			return err
		}
	}

	// The comet node runs now, so a Commit can switch to the native app and
	// enable the servers at the same time.
	m.mu.Lock()
	var err error
	if m.isEmbeddedApp() {
		m.logger.Debug("using embedded app, not continuing with grpc or api servers")
	} else {
		err = m.enableGRPCAndAPIServers(m.nativeApp)
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}

	// One reporter in the outer process, regardless of the active app version.
	// Start only after setup succeeds so startup errors cannot leak this worker.
	m.g.Go(func() error {
		versionreport.Run(m.ctx, m.cmNode, m.svrCtx.Viper, m.logger)
		return nil
	})

	// wait for signal capture and gracefully return
	// we are guaranteed to be waiting for the quit-signal listener goroutine.
	return m.g.Wait()
}

// enableGRPCAndAPIServers enables the gRPC and API servers for the provided application if configured to do so.
// It registers transaction, Tendermint, and node services, and starts the gRPC and API servers if enabled.
// Only the first call with an app does this; a later call does nothing. The caller must hold m.mu.
func (m *Multiplexer) enableGRPCAndAPIServers(app servertypes.Application) error {
	if m.serversEnabled {
		return nil
	}
	if app == nil {
		return fmt.Errorf("unable to enable grpc and api servers, app is nil")
	}
	m.serversEnabled = true
	// if we are running natively and have specified to enable gRPC or API servers
	// we need to register the relevant services.
	if m.svrCfg.API.Enable || m.svrCfg.GRPC.Enable {
		m.logger.Debug("registering services and local comet client")
		m.clientContext = m.clientContext.WithClient(local.New(m.cmNode))
		app.RegisterTxService(m.clientContext)
		app.RegisterTendermintService(m.clientContext)
		app.RegisterNodeService(m.clientContext, m.svrCfg)
	}

	// startGRPCServer the grpc server in the case of a native app. If using an embedded app
	// it will use that instead.
	if m.svrCfg.GRPC.Enable {
		grpcServer, clientContext, err := m.startGRPCServer()
		if err != nil {
			return err
		}
		m.clientContext = clientContext // update client context with grpc

		// startAPIServer starts the api server for a native app. If using an embedded app
		// it will use that instead.
		if m.svrCfg.API.Enable {
			if err := m.initTelemetry(); err != nil {
				return err
			}

			if err := m.startAPIServer(grpcServer, m.metrics); err != nil {
				return err
			}
		}
	}
	return nil
}

// startApp starts either the native app, or an embedded app.
func (m *Multiplexer) startApp() error {
	// prepare correct version
	currentVersion, err := m.versions.GetForAppVersion(m.appVersion)
	if err != nil && errors.Is(err, ErrNoVersionFound) {
		// no version found, assume latest
		if _, err := m.startNativeApp(); err != nil {
			return fmt.Errorf("failed to start native app: %w", err)
		}
		return nil
	} else if err != nil {
		return fmt.Errorf("failed to get app for version %d: %w", m.appVersion, err)
	}

	// start the correct version
	if currentVersion.Appd == nil {
		return fmt.Errorf("appd is nil for version %d", m.appVersion)
	}

	if currentVersion.Appd.IsStopped() {
		programArgs, err := m.embeddedAppStartArgs(currentVersion)
		if err != nil {
			return err
		}

		// start an embedded app.
		m.logger.Debug("starting embedded app", "app_version", currentVersion.AppVersion, "args", programArgs)
		if err := currentVersion.Appd.Start(programArgs...); err != nil {
			return fmt.Errorf("failed to start app: %w", err)
		}

		if currentVersion.Appd.IsStopped() { // should never happen
			return fmt.Errorf("app failed to start")
		}

		m.started = true
		m.activeVersion = currentVersion
		m.watchEmbeddedApp(currentVersion.AppVersion, currentVersion.Appd.Exited())
	}

	if err := m.initRemoteGrpcConn(); err != nil {
		return err
	}

	// The watcher cannot close a connection that did not exist yet, so catch a
	// child that died while the connection was being set up.
	if currentVersion.Appd.IsStopped() {
		return fmt.Errorf("embedded app for version %d exited while starting", currentVersion.AppVersion)
	}
	return nil
}

// syncAppVersion switches to the app version in the app's committed state when
// it is newer than the one from CometBFT state, and after StartWithPreviousApp.
// It keeps the Info answer of the embedded app until the next app commits.
func (m *Multiplexer) syncAppVersion() error {
	app, err := m.getApp()
	if err != nil {
		return fmt.Errorf("failed to get app for version %d: %w", m.appVersion, err)
	}
	info, err := app.Info(&abci.RequestInfo{})
	if err != nil {
		return fmt.Errorf("failed to get app info: %w", err)
	}
	appVersion := max(info.AppVersion, m.nextAppVersion)
	if appVersion <= m.appVersion {
		return nil
	}

	// The node stopped after the running app committed the upgrade block and
	// before the next app committed a block.

	m.logger.Info("switching to app version from committed app state", "from_app_version", m.appVersion, "to_app_version", appVersion)
	m.appVersion = appVersion
	m.nextAppVersion = appVersion
	if m.isNativeApp() {
		return nil
	}
	m.switchInfo = info

	if _, err := m.versions.GetForAppVersion(m.appVersion); errors.Is(err, ErrNoVersionFound) {
		// Start enables the gRPC and API servers for the native app after the comet node starts.
		if err := m.stopEmbeddedApp(); err != nil {
			return fmt.Errorf("failed to stop embedded app: %w", err)
		}
		_, err := m.startNativeApp()
		return err
	}

	_, err = m.getApp()
	return err
}

// watchEmbeddedApp watches a just-started embedded app and surfaces an
// unexpected exit as an error on the multiplexer's errgroup, so the parent
// process exits instead of hanging silently. Exits that are part of an
// operator-initiated stop (a version switch or a graceful shutdown) are not
// errors: stopEmbeddedApp cancels the watcher before interrupting the child,
// and an OS quit signal cancels m.ctx, which the watch context is derived
// from.
func (m *Multiplexer) watchEmbeddedApp(appVersion uint64, exited <-chan error) {
	watchCtx, cancel := context.WithCancel(m.ctx)
	m.cancelEmbeddedAppWatcher = cancel

	m.g.Go(func() error {
		select {
		case err := <-exited:
			// The watch context may have been cancelled concurrently with the
			// exit being delivered; if so, the exit is expected.
			select {
			case <-watchCtx.Done():
				return nil
			default:
			}

			// Close the ABCI connection so a handshake already in flight fails
			// instead of queueing forever against the dead child: the remote
			// clients call with grpc.WaitForReady(true), so without this the
			// main goroutine stays parked in startCmtNode and never observes
			// the error below.
			m.mu.Lock()
			if closeErr := m.stopGRPCConnection(); closeErr != nil {
				m.logger.Error("failed to close gRPC connection after embedded app exited", "err", closeErr)
			}
			m.mu.Unlock()

			if err != nil {
				return fmt.Errorf("embedded app for version %d exited unexpectedly: %w", appVersion, err)
			}
			return fmt.Errorf("embedded app for version %d exited unexpectedly", appVersion)
		case <-watchCtx.Done():
			return nil
		}
	})
}

// embeddedAppAddress returns the ABCI address that an embedded app listens on
// and that the multiplexer dials. The child ABCI server has no authentication,
// so a TCP address is always moved to a loopback host. forced is true when the
// configured host was not loopback.
func (m *Multiplexer) embeddedAppAddress() (address string, configured string, forced bool, err error) {
	// The merged viper configuration must contain the same address for both
	// the ABCI client and server, so that the app state machine runs on the
	// port which the consensus engine expects.
	const (
		flagABCIClientAddr = "proxy_app"
		flagABCIServerAddr = "address"
	)

	abciClientAddr := m.svrCtx.Viper.GetString(flagABCIClientAddr)
	abciServerAddr := m.svrCtx.Viper.GetString(flagABCIServerAddr)
	if abciServerAddr != abciClientAddr {
		return "", "", false, fmt.Errorf("ABCI client and server addresses must match:\n client=%s\n server=%s\n"+
			"To resolve, please configure the ABCI client (via --proxy_app flag) to match the ABCI server (via --address flag)", abciClientAddr, abciServerAddr)
	}
	address, forced, err = loopbackABCIAddress(abciServerAddr)
	return address, abciServerAddr, forced, err
}

// loopbackABCIAddress returns address with its TCP host replaced by
// 127.0.0.1 if the host is not loopback. A unix socket address is returned
// unchanged. The result always has a scheme.
func loopbackABCIAddress(address string) (string, bool, error) {
	if strings.HasPrefix(address, "unix://") {
		return address, false, nil
	}
	hostPort := address
	if scheme, rest, ok := strings.Cut(address, "://"); ok {
		if scheme != "tcp" {
			return "", false, fmt.Errorf("unsupported ABCI address %q: use tcp:// or unix://", address)
		}
		hostPort = rest
	}
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", false, fmt.Errorf("invalid ABCI address %q: %w", address, err)
	}
	if port == "" {
		return "", false, fmt.Errorf("invalid ABCI address %q: missing port", address)
	}
	if host == "localhost" {
		return "tcp://" + hostPort, false, nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return "tcp://" + hostPort, false, nil
	}
	return "tcp://" + net.JoinHostPort("127.0.0.1", port), true, nil
}

// embeddedAppStartArgs returns the arguments to start an embedded app. The
// --address argument comes last so that it overrides both the child's default
// and any forwarded operator value, and matches the address that
// initRemoteGrpcConn dials.
func (m *Multiplexer) embeddedAppStartArgs(version Version) ([]string, error) {
	address, configured, forced, err := m.embeddedAppAddress()
	if err != nil {
		return nil, err
	}
	if forced {
		m.logger.Warn("embedded app ABCI address is not loopback; listening on loopback instead",
			"configured", configured, "address", address)
	}
	return append(version.GetStartArgs(m.startFlags), "--address="+address), nil
}

// initRemoteGrpcConn initializes a gRPC connection to the remote application client and configures transport credentials.
func (m *Multiplexer) initRemoteGrpcConn() error {
	abciServerAddr, _, _, err := m.embeddedAppAddress()
	if err != nil {
		return err
	}

	// remove tcp:// prefix if present
	abciServerAddr = strings.TrimPrefix(abciServerAddr, "tcp://")

	conn, err := grpc.NewClient(
		abciServerAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallSendMsgSize(math.MaxInt32),
			grpc.MaxCallRecvMsgSize(math.MaxInt32),
		),
	)
	if err != nil {
		return fmt.Errorf("failed to prepare app connection: %w", err)
	}

	m.logger.Info("initialized remote app client", "address", abciServerAddr)
	m.conn = conn
	return nil
}

// startGRPCServer initializes and starts a gRPC server if enabled in the configuration, returning the server and updated context.
func (m *Multiplexer) startGRPCServer() (*grpc.Server, client.Context, error) {
	_, _, err := net.SplitHostPort(m.svrCfg.GRPC.Address)
	if err != nil {
		return nil, m.clientContext, err
	}

	maxSendMsgSize := m.svrCfg.GRPC.MaxSendMsgSize
	if maxSendMsgSize == 0 {
		maxSendMsgSize = serverconfig.DefaultGRPCMaxSendMsgSize
	}

	maxRecvMsgSize := m.svrCfg.GRPC.MaxRecvMsgSize
	if maxRecvMsgSize == 0 {
		maxRecvMsgSize = serverconfig.DefaultGRPCMaxRecvMsgSize
	}

	// if gRPC is enabled, configure gRPC client for gRPC gateway
	grpcClient, err := grpc.NewClient(
		m.svrCfg.GRPC.Address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.ForceCodec(codec.NewProtoCodec(m.clientContext.InterfaceRegistry).GRPCCodec()),
			grpc.MaxCallRecvMsgSize(maxRecvMsgSize),
			grpc.MaxCallSendMsgSize(maxSendMsgSize),
		),
	)
	if err != nil {
		return nil, m.clientContext, err
	}

	m.clientContext = m.clientContext.WithGRPCClient(grpcClient)
	m.logger.Debug("gRPC client assigned to client context", "target", m.svrCfg.GRPC.Address)
	grpcSrv, err := servergrpc.NewGRPCServer(m.clientContext, m.nativeApp, m.svrCfg.GRPC, servergrpc.WithGRPCServerOptions(
		grpcServerOptions(grpcMaxConnectionIdle)...,
	))
	if err != nil {
		return nil, m.clientContext, err
	}

	coreEnv, err := m.cmNode.ConfigureRPC()
	if err != nil {
		return nil, m.clientContext, err
	}

	blockAPI := coregrpc.NewBlockAPI(coreEnv)
	coregrpc.RegisterBlockAPIServer(grpcSrv, blockAPI)

	m.g.Go(func() error {
		return blockAPI.StartNewBlockEventListener(m.ctx)
	})

	lis, err := listenGRPC(m.svrCfg.GRPC.Address, maxGRPCConnections)
	if err != nil {
		return nil, m.clientContext, err
	}

	// Start the gRPC server in a goroutine. Note, the provided ctx will ensure
	// that the server is gracefully shut down.
	m.g.Go(func() error {
		return serveGRPC(m.ctx, m.logger.With(log.ModuleKey, "grpc-server"), lis, grpcSrv)
	})

	m.conn = grpcClient
	return grpcSrv, m.clientContext, nil
}

// maxGRPCConnections caps the number of connections the app gRPC server
// serves at once. It matches the SDK default for the API server
// (api.max-open-connections). Extra connections wait in the kernel accept
// queue and do not use a file descriptor of this process.
const maxGRPCConnections = 1000

// grpcMaxConnectionIdle is the time after which the app gRPC server closes
// a connection that has no open RPC. Without it, idle clients can hold all
// maxGRPCConnections slots. A client connects again on its next RPC.
const grpcMaxConnectionIdle = 5 * time.Minute

// grpcServerOptions returns the options of the app gRPC server. The server
// closes a connection that has no open RPC for maxConnectionIdle.
func grpcServerOptions(maxConnectionIdle time.Duration) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(observability.UnaryPrometheusInterceptor()),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: maxConnectionIdle}),
	}
}

// listenGRPC opens the app gRPC listener on address and caps it at maxConns
// concurrent connections.
func listenGRPC(address string, maxConns int) (net.Listener, error) {
	lis, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on address %s: %w", address, err)
	}
	return netutil.LimitListener(lis, maxConns), nil
}

// serveGRPC serves grpcSrv on lis until ctx is done, then stops it
// gracefully. It replaces servergrpc.StartGRPCServer, which opens its own
// listener and so cannot apply a connection cap.
func serveGRPC(ctx context.Context, logger log.Logger, lis net.Listener, grpcSrv *grpc.Server) error {
	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting gRPC server...", "address", lis.Addr().String())
		errCh <- grpcSrv.Serve(lis)
	}()

	select {
	case <-ctx.Done():
		logger.Info("stopping gRPC server...", "address", lis.Addr().String())
		grpcSrv.GracefulStop()
		return nil
	case err := <-errCh:
		logger.Error("failed to start gRPC server", "err", err)
		return err
	}
}

// startAPIServer initializes and starts the API server, setting up routes, telemetry, and running it within an error group.
func (m *Multiplexer) startAPIServer(grpcSrv *grpc.Server, metrics *telemetry.Metrics) error {
	if m.isEmbeddedApp() {
		return fmt.Errorf("cannot start api server for embedded app")
	}

	m.clientContext = m.clientContext.WithHomeDir(m.svrCtx.Config.RootDir)

	apiSrv := api.New(m.clientContext, m.logger.With(log.ModuleKey, "api-server"), grpcSrv)
	m.nativeApp.RegisterAPIRoutes(apiSrv, m.svrCfg.API)

	if m.svrCfg.Telemetry.Enabled {
		apiSrv.SetTelemetry(metrics)
	}

	m.logger.Debug("starting api server")
	m.g.Go(func() error {
		return apiSrv.Start(m.ctx, m.svrCfg)
	})
	return nil
}

// startNativeApp starts a native app.
func (m *Multiplexer) startNativeApp() (servertypes.Application, error) {
	traceWriter, err := getTraceWriter(m.svrCtx)
	if err != nil {
		return nil, err
	}
	m.traceWriter = traceWriter

	home := m.svrCtx.Config.RootDir
	db, err := appdb.Open(home, server.GetAppDBBackend(m.svrCtx.Viper))
	if err != nil {
		return nil, err
	}

	m.logger.Debug("creating native app", "app_version", m.appVersion)
	m.nativeApp = m.appCreator(m.logger, db, m.traceWriter, m.svrCtx.Viper)
	m.started = true
	return m.nativeApp, nil
}

func getTraceWriter(svrCtx *server.Context) (traceWriter io.WriteCloser, err error) {
	traceWriterFile := svrCtx.Viper.GetString(flagTraceStore)
	traceWriter, err = openTraceWriter(traceWriterFile)
	if err != nil {
		return nil, err
	}
	return traceWriter, nil
}

// openTraceWriter opens a trace writer for the given file.
// If the file is empty, it returns no writer and no error.
func openTraceWriter(traceWriterFile string) (w io.WriteCloser, err error) {
	if traceWriterFile == "" {
		return w, nil
	}
	return os.OpenFile(
		traceWriterFile,
		os.O_WRONLY|os.O_APPEND|os.O_CREATE,
		0o666,
	)
}

// getApp gets the appropriate app based on the latest application version.
func (m *Multiplexer) getApp() (servertypes.ABCI, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getAppLocked()
}

// getAppLocked is getApp for callers that hold m.mu.
func (m *Multiplexer) getAppLocked() (servertypes.ABCI, error) {
	m.logger.Debug("getting app", "app_version", m.appVersion, "next_app_version", m.nextAppVersion)

	// get the appropriate version for the latest app version.
	currentVersion, err := m.versions.GetForAppVersion(m.appVersion)
	if err != nil && !errors.Is(err, ErrNoVersionFound) {
		// The app version is older than, or in a gap between, the registered
		// embedded versions. Nothing can serve it, so fail instead of guessing.
		return nil, err
	}
	if err != nil {
		// The app version is newer than every embedded version, so it is served
		// by the native app. If we are switching from an embedded binary to the
		// native one, we need to ensure that we stop it before we start the native app.
		if err := m.stopEmbeddedApp(); err != nil {
			return nil, fmt.Errorf("failed to stop embedded app: %w", err)
		}

		if m.nativeApp == nil {
			m.logger.Info("using latest app", "app_version", m.appVersion)
			app, err := m.startNativeApp()
			if err != nil {
				return nil, fmt.Errorf("failed to start latest app: %w", err)
			}
			m.wirePendingSequencer(app)

			// The servers need the comet node. It does not exist yet when the
			// handshake in startCmtNode replays the upgrade block; Start
			// enables the servers after startCmtNode returns.
			if m.cmNode != nil {
				if err := m.enableGRPCAndAPIServers(app); err != nil {
					return nil, fmt.Errorf("failed to enable gRPC and API servers: %w", err)
				}
			}
		}

		return m.nativeApp, nil
	}

	// check if we need to start the app or if we have a different app running
	if !m.started || currentVersion.AppVersion > m.activeVersion.AppVersion {
		if m.isServedByRunningEmbeddedApp(currentVersion) {
			// The running binary also serves the new app version (celestia-app
			// v3 serves app versions 1, 2 and 3), so switch without restarting it.
			m.logger.Info("switching app version served by the running embedded app", "from_app_version", m.activeVersion.AppVersion, "to_app_version", currentVersion.AppVersion)
			m.activeVersion = currentVersion
		} else {
			m.logger.Info("Using ABCI remote connection", "maximum_app_version", m.activeVersion.AppVersion, "abci_version", m.activeVersion.ABCIVersion.String(), "chain_id", m.chainID)
			if err := m.startEmbeddedApp(currentVersion); err != nil {
				return nil, fmt.Errorf("failed to start embedded app: %w", err)
			}
		}
	}

	switch m.activeVersion.ABCIVersion {
	case ABCIClientVersion1:
		return NewRemoteABCIClientV1(m.conn, m.chainID, m.appVersion), nil
	case ABCIClientVersion2:
		return NewRemoteABCIClientV2(m.conn), nil
	}

	return nil, fmt.Errorf("unknown ABCI client version %d", m.activeVersion.ABCIVersion)
}

// startEmbeddedApp starts an embedded version of the app.
func (m *Multiplexer) startEmbeddedApp(version Version) error {
	m.logger.Info("starting embedded app", "app_version", version.AppVersion, "abci_version", version.ABCIVersion.String())
	if version.Appd == nil {
		return fmt.Errorf("appd is nil for version %d", m.activeVersion.AppVersion)
	}

	// stop the existing app version if one is currently running.
	if err := m.stopEmbeddedApp(); err != nil {
		return fmt.Errorf("failed to stop active version: %w", err)
	}

	if version.Appd.IsStopped() {
		for _, preHandler := range version.PreHandlers {
			preCmd, err := version.Appd.CreateExecCommand(preHandler)
			if err == nil {
				err = preCmd.Run()
			}
			if err != nil {
				m.logger.Warn("PreHandler failed, continuing without successful PreHandler", "err", err)
				// Continue anyway as the pre-handler might be optional
			}
		}

		// start the new app
		programArgs, err := m.embeddedAppStartArgs(version)
		if err != nil {
			return err
		}

		m.logger.Info("Starting app for version", "app_version", version.AppVersion, "args", programArgs)
		if err := version.Appd.Start(programArgs...); err != nil {
			return fmt.Errorf("failed to start app for version %d: %w", m.appVersion, err)
		}

		if version.Appd.IsStopped() {
			return fmt.Errorf("app for version %d stopped", version.AppVersion)
		}

		m.activeVersion = version
		m.started = true
		m.watchEmbeddedApp(version.AppVersion, version.Appd.Exited())
	}
	return nil
}

// embeddedVersionRunning returns true if there is an active version specified which is running.
func (m *Multiplexer) embeddedVersionRunning() bool {
	return m.activeVersion.Appd != nil && m.activeVersion.Appd.IsRunning()
}

// isServedByRunningEmbeddedApp reports whether the running embedded binary is
// the one registered for version, so switching to it needs no restart.
func (m *Multiplexer) isServedByRunningEmbeddedApp(version Version) bool {
	return m.embeddedVersionRunning() && m.activeVersion.Appd == version.Appd
}

// startCmtNode initializes and starts a CometBFT node, sets up cleanup tasks, and assigns it to the Multiplexer instance.
func (m *Multiplexer) startCmtNode() error {
	cfg := m.svrCtx.Config
	nodeKey, err := p2p.LoadOrGenNodeKey(cfg.NodeKeyFile())
	if err != nil {
		return err
	}

	cmNode, err := node.NewNodeWithContext(
		m.ctx,
		cfg,
		pvm.LoadOrGenFilePV(cfg.PrivValidatorKeyFile(), cfg.PrivValidatorStateFile()),
		nodeKey,
		proxy.NewConnSyncLocalClientCreator(m),
		internal.GetGenDocProvider(cfg),
		cmtcfg.DefaultDBProvider,
		node.DefaultMetricsProvider(cfg.Instrumentation),
		servercmtlog.CometLoggerWrapper{Logger: m.logger},
	)
	if err != nil {
		return err
	}

	if p, ok := cmNode.Mempool().(mempool.PendingSequencer); ok {
		m.mu.Lock()
		m.pendingSequencer = p
		m.wirePendingSequencer(m.nativeApp)
		m.mu.Unlock()
	}

	if err := cmNode.Start(); err != nil {
		return err
	}

	m.mu.Lock()
	m.cmNode = cmNode
	m.mu.Unlock()
	return nil
}

// pendingSequencerSetter is implemented by apps that read pending sequences
// from the node's mempool in QuerySequence.
type pendingSequencerSetter interface {
	SetPendingSequencer(mempool.PendingSequencer)
}

// wirePendingSequencer lets an in-process app serve QuerySequence from the
// node's mempool instead of its recheck-dependent checkState. Hold m.mu.
func (m *Multiplexer) wirePendingSequencer(app servertypes.Application) {
	if s, ok := app.(pendingSequencerSetter); ok && m.pendingSequencer != nil {
		s.SetPendingSequencer(m.pendingSequencer)
		m.logger.Info("QuerySequence reads pending sequences from the mempool")
	}
}

// Stop stops the multiplexer and all its components. It intentionally proceeds
// even if an error occurs in order to shut down as many components as possible.
func (m *Multiplexer) Stop() error {
	m.logger.Info("stopping multiplexer")
	if err := m.stopCometNode(); err != nil {
		fmt.Println(err)
	}
	if err := m.stopNativeApp(); err != nil {
		fmt.Println(err)
	}
	if err := m.stopEmbeddedApp(); err != nil {
		fmt.Println(err)
	}
	if err := m.stopGRPCConnection(); err != nil {
		fmt.Println(err)
	}
	if err := m.stopTraceWriter(); err != nil {
		fmt.Println(err)
	}
	return nil
}

func (m *Multiplexer) stopCometNode() error {
	if m.cmNode == nil {
		return nil
	}
	if !m.cmNode.IsRunning() {
		return nil
	}
	m.logger.Info("stopping comet node")
	if err := m.cmNode.Stop(); err != nil {
		return fmt.Errorf("failed to stop comet node: %w", err)
	}
	return nil
}

func (m *Multiplexer) stopNativeApp() error {
	if m.nativeApp == nil {
		return nil
	}
	m.logger.Info("stopping native app")
	if err := m.nativeApp.Close(); err != nil {
		return fmt.Errorf("failed to close native app: %w", err)
	}
	return nil
}

// stopEmbeddedApp stops any embedded app versions if they are currently running.
func (m *Multiplexer) stopEmbeddedApp() error {
	// Mark any upcoming exit as expected before interrupting the child so the
	// embedded app watcher doesn't report the stop as a crash.
	if m.cancelEmbeddedAppWatcher != nil {
		m.cancelEmbeddedAppWatcher()
		m.cancelEmbeddedAppWatcher = nil
	}

	if !m.embeddedVersionRunning() {
		return nil
	}
	m.logger.Info("stopping embedded app for version", "active_app_version", m.activeVersion.AppVersion)
	if err := m.activeVersion.Appd.Stop(); err != nil {
		return fmt.Errorf("failed to stop embedded app for version %d: %w", m.activeVersion.AppVersion, err)
	}
	m.started = false
	m.activeVersion = Version{}
	return nil
}

func (m *Multiplexer) stopGRPCConnection() error {
	if m.conn == nil {
		return nil
	}
	m.logger.Info("stopping gRPC connection for ABCI")
	if err := m.conn.Close(); err != nil {
		return fmt.Errorf("failed to close gRPC connection: %w", err)
	}
	m.conn = nil
	return nil
}

func (m *Multiplexer) stopTraceWriter() error {
	if m.traceWriter == nil {
		return nil
	}
	m.logger.Info("stopping trace writer")
	return m.traceWriter.Close()
}

// initTelemetry initializes telemetry if it hasn't been initialized yet.
// It is idempotent: subsequent calls are no-ops. This prevents "duplicate
// metrics collector registration attempted" errors when
// enableGRPCAndAPIServers is called more than once (e.g. during a version
// switch).
func (m *Multiplexer) initTelemetry() error {
	if m.metrics != nil {
		return nil
	}
	metrics, err := telemetry.New(m.svrCfg.Telemetry)
	if err != nil {
		return err
	}
	m.metrics = metrics
	return nil
}

// emitServerInfoMetrics emits server info related metrics using application telemetry.
func emitServerInfoMetrics() {
	var ls []metrics.Label

	versionInfo := version.NewInfo()
	if len(versionInfo.GoVersion) > 0 {
		ls = append(ls, telemetry.NewLabel("go", versionInfo.GoVersion))
	}
	if len(versionInfo.CosmosSdkVersion) > 0 {
		ls = append(ls, telemetry.NewLabel("version", versionInfo.CosmosSdkVersion))
	}

	if len(ls) == 0 {
		return
	}

	telemetry.SetGaugeWithLabels([]string{"server", "info"}, 1, ls)
}

// getCtx returns an errgroup whose context is cancelled either by an OS quit
// signal or by any goroutine in the group returning an error.
//
// It intentionally does not use server.ListenForQuitSignals: that helper's
// goroutine blocks until a signal arrives without ever observing the group's
// context, which would keep g.Wait from returning when another goroutine in
// the group fails (e.g. the embedded app watcher).
func getCtx(svrCtx *server.Context) (*errgroup.Group, context.Context) {
	ctx, cancelFn := context.WithCancel(context.Background())
	g, ctx := errgroup.WithContext(ctx)

	// listen for quit signals so the calling parent process can gracefully exit
	g.Go(func() error {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sigCh)

		select {
		case sig := <-sigCh:
			svrCtx.Logger.Info("caught signal", "signal", sig.String())
			cancelFn()
		case <-ctx.Done():
		}
		return nil
	})

	return g, ctx
}
