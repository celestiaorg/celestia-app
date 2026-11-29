package abci

import (
	"fmt"

	"github.com/celestiaorg/celestia-app/v12/multiplexer/appd"
	"github.com/celestiaorg/celestia-app/v12/multiplexer/internal"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/node"
	pvm "github.com/cometbft/cometbft/privval"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/spf13/cast"
	"github.com/spf13/viper"
)

const (
	// envDBWALFsync passes the node's resolved [storage] db_wal_fsync mode
	// ("always" or "catchup") to an embedded app.
	envDBWALFsync = "CELESTIA_DB_WAL_FSYNC"
	// configSpeedups is the app.toml key that says when the speedups run.
	configSpeedups = "performance.speedups"
)

// speedupsMode reads performance.speedups; a missing key means "catchup".
func speedupsMode(v *viper.Viper) (string, error) {
	return baseapp.ParseSpeedups(cast.ToString(v.Get(configSpeedups)))
}

// filePV loads the node's file private validator once; the node and the
// db_wal_fsync check share it.
func (m *Multiplexer) filePV() *pvm.FilePV {
	if m.pv == nil {
		cfg := m.svrCtx.Config
		m.pv = pvm.LoadOrGenFilePV(cfg.PrivValidatorKeyFile(), cfg.PrivValidatorStateFile())
	}
	return m.pv
}

// setDBWALFsyncEnv passes the resolved db_wal_fsync mode to an embedded app
// about to start, in CELESTIA_DB_WAL_FSYNC.
func (m *Multiplexer) setDBWALFsyncEnv(a *appd.Appd) error {
	if m.svrCtx == nil || m.isGrpcOnly() {
		return nil // no node writes blocks; the app keeps its own rule
	}
	mode, err := m.dbWALFsyncMode()
	if err != nil {
		return fmt.Errorf("resolve db_wal_fsync for the embedded app: %w", err)
	}
	m.logger.Info("embedded app database WAL fsync mode", "app", a.Version(), "db_wal_fsync", mode)
	a.SetExtraEnv(envDBWALFsync + "=" + mode)
	return nil
}

// dbWALFsyncMode resolves [storage] db_wal_fsync to "always" or "catchup".
// Before the node exists it reads the node's state; while the node runs it
// asks the node, which may latch to "always" first.
func (m *Multiplexer) dbWALFsyncMode() (string, error) {
	if n := m.node.Load(); n != nil {
		return n.CurrentDBWALFsync()
	}
	cfg := m.svrCtx.Config
	return node.ResolveDBWALFsync(cfg, m.filePV(), internal.GetGenDocProvider(cfg), cmtcfg.DefaultDBProvider)
}

// catchingUp reports whether CometBFT is block syncing. Without a node (gRPC
// only, or during the handshake) it is false.
func (m *Multiplexer) catchingUp() bool {
	n := m.node.Load()
	if n == nil {
		return false
	}
	r := n.ConsensusReactor()
	return r != nil && r.WaitSync()
}

// catchingUpSetter is implemented by the native app's BaseApp.
type catchingUpSetter interface {
	SetCatchingUp(bool)
}

// applyCatchUp applies the catch-up signal, read once at the start of a
// block, to app for that block: the native app takes it as its speedups
// signal, a v1 client batches DeliverTx only while the speedups are on. Both
// paths give identical results; only their speed differs.
func (m *Multiplexer) applyCatchUp(height int64, catchingUp bool, app any) {
	m.mu.Lock()
	if !m.catchUpLogged || m.lastCatchingUp != catchingUp {
		m.logger.Info("catch-up speedups", "height", height, "catching_up", catchingUp, "speedups", m.speedups)
	}
	m.catchUpLogged, m.lastCatchingUp = true, catchingUp
	m.mu.Unlock()

	switch a := app.(type) {
	case *RemoteABCIClientV1:
		mode := m.speedups
		if mode == "" {
			mode = baseapp.SpeedupsCatchUp
		}
		on := mode == baseapp.SpeedupsAlways || (mode == baseapp.SpeedupsCatchUp && catchingUp)
		a.deliverTxBatch = m.deliverTxBatch && on
	case catchingUpSetter:
		a.SetCatchingUp(catchingUp)
	}
}
