package abci

import (
	"context"
	"math/rand"
	"os"
	"testing"
	"time"

	"cosmossdk.io/log"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/libs/walfsync"
	pvm "github.com/cometbft/cometbft/privval"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/baseapp"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	servertypes "github.com/cosmos/cosmos-sdk/server/types"
	"github.com/stretchr/testify/require"
)

// walFsyncHome returns a server context for a node home whose genesis
// validator set holds the local file key (validator) or another key.
func walFsyncHome(t *testing.T, validator bool, mode, remoteSigner string) *server.Context {
	t.Helper()
	walfsync.SetResolvedMode("")
	t.Cleanup(func() { walfsync.SetResolvedMode("") })

	cfg := cmtcfg.DefaultConfig()
	cfg.SetRoot(t.TempDir())
	cmtcfg.EnsureRoot(cfg.RootDir)
	require.NoError(t, os.MkdirAll(cfg.DBDir(), 0o755))
	cfg.Storage.DBWALFsync = mode
	cfg.PrivValidatorListenAddr = remoteSigner

	pv := pvm.LoadOrGenFilePV(cfg.PrivValidatorKeyFile(), cfg.PrivValidatorStateFile())
	pub := ed25519.GenPrivKey().PubKey()
	if validator {
		pub = pv.Key.PubKey
	}
	gen := &cmttypes.GenesisDoc{
		ChainID:         "test",
		GenesisTime:     time.Unix(1_600_000_000, 0).UTC(),
		ConsensusParams: cmttypes.DefaultConsensusParams(),
		Validators:      []cmttypes.GenesisValidator{{PubKey: pub, Power: 10}},
	}
	require.NoError(t, gen.ValidateAndComplete())
	require.NoError(t, gen.SaveAs(cfg.GenesisFile()))

	svrCtx := server.NewDefaultContext()
	svrCtx.Config = cfg
	return svrCtx
}

// The multiplexer resolves db_wal_fsync before the node exists: "always" for
// a validator or a remote signer, "catchup" otherwise, and explicit modes as set.
func TestDBWALFsyncModeBeforeNode(t *testing.T) {
	for _, tc := range []struct {
		name         string
		validator    bool
		mode         string
		remoteSigner string
		want         string
	}{
		{"validator", true, "", "", walfsync.ModeAlways},
		{"validator auto", true, walfsync.ModeAuto, "", walfsync.ModeAlways},
		{"non-validator", false, "", "", walfsync.ModeCatchup},
		{"remote signer", false, walfsync.ModeAuto, "tcp://127.0.0.1:26659", walfsync.ModeAlways},
		{"explicit catchup validator", true, walfsync.ModeCatchup, "", walfsync.ModeCatchup},
		{"explicit always", false, walfsync.ModeAlways, "", walfsync.ModeAlways},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Multiplexer{svrCtx: walFsyncHome(t, tc.validator, tc.mode, tc.remoteSigner), logger: log.NewNopLogger()}
			got, err := m.dbWALFsyncMode()
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			needsKey := walfsync.IsAuto(tc.mode) && tc.remoteSigner == ""
			require.Equal(t, needsKey, m.pv != nil, "the file PV is loaded only to check the validator set, and kept for the node")
		})
	}
}

// Once the node in this process resolved the mode (it does so before the
// handshake starts the first app), the multiplexer reuses it.
func TestDBWALFsyncModeReusesNodeResolution(t *testing.T) {
	m := &Multiplexer{svrCtx: walFsyncHome(t, false, "", ""), logger: log.NewNopLogger()}
	walfsync.SetResolvedMode(walfsync.ModeAlways)
	got, err := m.dbWALFsyncMode()
	require.NoError(t, err)
	require.Equal(t, walfsync.ModeAlways, got)
}

// A home that cannot be resolved (here, no genesis file) gives the embedded
// app "always" instead of failing its start.
func TestChildDBWALFsyncFailsSafe(t *testing.T) {
	walfsync.SetResolvedMode("")
	svrCtx := server.NewDefaultContext()
	svrCtx.Config.SetRoot(t.TempDir())
	m := &Multiplexer{svrCtx: svrCtx, logger: log.NewNopLogger()}
	_, err := m.dbWALFsyncMode()
	require.Error(t, err)
	require.Equal(t, walfsync.ModeAlways, m.childDBWALFsync())
	require.Nil(t, m.pv, "no key is created outside a node home")
}

func TestSpeedupsMode(t *testing.T) {
	svrCtx := server.NewDefaultContext()
	m, err := NewMultiplexer(svrCtx, serverconfig.Config{}, client.Context{}, nil, Versions{{AppVersion: 3}}, "test", 3, nil)
	require.NoError(t, err)
	require.Equal(t, baseapp.SpeedupsCatchUp, m.speedups, "missing key means catchup")

	svrCtx.Viper.Set(configSpeedups, "ALWAYS")
	m, err = NewMultiplexer(svrCtx, serverconfig.Config{}, client.Context{}, nil, Versions{{AppVersion: 3}}, "test", 3, nil)
	require.NoError(t, err)
	require.Equal(t, baseapp.SpeedupsAlways, m.speedups)

	svrCtx.Viper.Set(configSpeedups, "sometimes")
	_, err = NewMultiplexer(svrCtx, serverconfig.Config{}, client.Context{}, nil, Versions{{AppVersion: 3}}, "test", 3, nil)
	require.ErrorContains(t, err, `invalid speedups "sometimes"`)
}

// Without a node (gRPC only, or during the handshake) the node is not catching up.
func TestCatchingUpWithoutNode(t *testing.T) {
	require.False(t, (&Multiplexer{}).catchingUp())
}

// DeliverTx batching runs only when the speedups are on for the block, and
// the responses are the same whichever path each block takes.
func TestDeliverTxBatchCatchUpGate(t *testing.T) {
	blocks := randBlocks(rand.New(rand.NewSource(11)), 12)
	_, stock := newBatchChild(t, true, false)
	want := finalizeAll(t, stock, blocks)

	for _, tc := range []struct {
		speedups       string
		deliverTxBatch bool
		catchingUp     bool
		wantBatch      bool
	}{
		{baseapp.SpeedupsCatchUp, true, true, true},
		{baseapp.SpeedupsCatchUp, true, false, false},
		{"", true, true, true},
		{baseapp.SpeedupsAlways, true, false, true},
		{baseapp.SpeedupsOff, true, true, false},
		{baseapp.SpeedupsAlways, false, true, false},
	} {
		m := &Multiplexer{logger: log.NewNopLogger(), speedups: tc.speedups, deliverTxBatch: tc.deliverTxBatch}
		child, client := newBatchChild(t, true, !tc.wantBatch)
		got := make([]*abci.ResponseFinalizeBlock, len(blocks))
		for i, txs := range blocks {
			m.applyCatchUp(int64(i+1), tc.catchingUp, client)
			require.Equal(t, tc.wantBatch, client.deliverTxBatch, "%+v", tc)
			resp, err := client.FinalizeBlock(finalizeReq(txs))
			require.NoError(t, err)
			got[i] = resp
		}
		require.Equal(t, want, got, "%+v", tc)
		require.Equal(t, tc.wantBatch, child.sawBatchPayload, "%+v", tc)
	}

	// Catch-up to tip and back between blocks: same responses as all per-tx.
	m := &Multiplexer{logger: log.NewNopLogger(), speedups: baseapp.SpeedupsCatchUp, deliverTxBatch: true}
	child, client := newBatchChild(t, true, false)
	for i, txs := range blocks {
		catchingUp := i < len(blocks)/2 || i == len(blocks)-1
		m.applyCatchUp(int64(i+1), catchingUp, client)
		resp, err := client.FinalizeBlock(finalizeReq(txs))
		require.NoError(t, err)
		require.Equal(t, want[i], resp, "block %d", i)
	}
	require.True(t, child.sawBatchPayload)
}

// catchUpApp is a native app that records the catch-up signal it gets
// before each FinalizeBlock.
type catchUpApp struct {
	servertypes.Application
	signals []bool
}

func (a *catchUpApp) SetCatchingUp(c bool) { a.signals = append(a.signals, c) }

func (a *catchUpApp) FinalizeBlock(*abci.RequestFinalizeBlock) (*abci.ResponseFinalizeBlock, error) {
	return &abci.ResponseFinalizeBlock{}, nil
}

// The native app gets the catch-up signal before every FinalizeBlock; with no
// node it is false.
func TestNativeAppCatchUpSignal(t *testing.T) {
	m, err := NewMultiplexer(server.NewDefaultContext(), serverconfig.Config{}, client.Context{}, nil, Versions{{AppVersion: 3}}, "test", 10, nil)
	require.NoError(t, err)
	app := &catchUpApp{}
	m.nativeApp = app
	for h := int64(1); h <= 2; h++ {
		_, err := m.FinalizeBlock(context.Background(), &abci.RequestFinalizeBlock{Height: h})
		require.NoError(t, err)
	}
	require.Equal(t, []bool{false, false}, app.signals)

	m.applyCatchUp(3, true, app)
	require.Equal(t, []bool{false, false, true}, app.signals)
}
