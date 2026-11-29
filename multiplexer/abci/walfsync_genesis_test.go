package abci

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"cosmossdk.io/log"
	cmtcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/secp256k1"
	"github.com/cometbft/cometbft/libs/walfsync"
	pvm "github.com/cometbft/cometbft/privval"
	sm "github.com/cometbft/cometbft/state"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/server"
	"github.com/stretchr/testify/require"
)

// gentxAppState returns an app_state with one gentx per gentx key and one
// exported staking validator per staking key.
func gentxAppState(gentx, staking []crypto.PubKey) json.RawMessage {
	key := func(k crypto.PubKey) string {
		return fmt.Sprintf(`{"@type":%q,"key":%q}`, typeEd25519PubKey, base64.StdEncoding.EncodeToString(k.Bytes()))
	}
	txs, vals := "", ""
	for i, k := range gentx {
		if i > 0 {
			txs += ","
		}
		txs += fmt.Sprintf(`{"body":{"messages":[{"@type":%q,"description":{"moniker":"v"},"pubkey":%s,"value":{"denom":"utia","amount":"1"}}],"memo":""},"auth_info":{},"signatures":[]}`, typeMsgCreateValidator, key(k))
	}
	for i, k := range staking {
		if i > 0 {
			vals += ","
		}
		vals += fmt.Sprintf(`{"operator_address":"x","consensus_pubkey":%s}`, key(k))
	}
	return json.RawMessage(fmt.Sprintf(`{"bank":{},"genutil":{"gen_txs":[%s]},"staking":{"params":{},"validators":[%s]}}`, txs, vals))
}

func TestFreshGenesisDBWALFsync(t *testing.T) {
	local := ed25519.GenPrivKey().PubKey()
	other := ed25519.GenPrivKey().PubKey()
	localKey := func() (crypto.PubKey, error) { return local, nil }
	genesis := func(appState json.RawMessage, validators ...cmttypes.GenesisValidator) *cmttypes.GenesisDoc {
		return &cmttypes.GenesisDoc{AppState: appState, Validators: validators}
	}
	for _, tc := range []struct {
		name   string
		mode   string
		genDoc *cmttypes.GenesisDoc
		pubKey func() (crypto.PubKey, error)
		want   string
	}{
		{"gentx has the key", walfsync.ModeAlways, genesis(gentxAppState([]crypto.PubKey{other, local}, nil)), localKey, walfsync.ModeAlways},
		{"staking validator has the key", walfsync.ModeAlways, genesis(gentxAppState(nil, []crypto.PubKey{local})), localKey, walfsync.ModeAlways},
		{"key absent", walfsync.ModeAlways, genesis(gentxAppState([]crypto.PubKey{other}, []crypto.PubKey{other})), localKey, walfsync.ModeCatchup},
		{"malformed app_state", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":`)), localKey, walfsync.ModeAlways},
		{"app_state not an object", walfsync.ModeAlways, genesis(json.RawMessage(`[]`)), localKey, walfsync.ModeAlways},
		{"no genutil", walfsync.ModeAlways, genesis(json.RawMessage(`{"staking":{"validators":[]}}`)), localKey, walfsync.ModeAlways},
		{"no staking", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]}}`)), localKey, walfsync.ModeAlways},
		{"gentx without body", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"gentx with another message", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{"body":{"messages":[{"@type":"/cosmos.bank.v1beta1.MsgSend"}]}}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"gentx without pubkey", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{"body":{"messages":[{"@type":"` + typeMsgCreateValidator + `"}]}}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"gentx bad key", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{"body":{"messages":[{"@type":"` + typeMsgCreateValidator + `","pubkey":{"@type":"` + typeEd25519PubKey + `","key":"AAAA"}}]}}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"staking secp256k1 key", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"staking":{"validators":[{"consensus_pubkey":{"@type":"/cosmos.crypto.secp256k1.PubKey","key":"AAAA"}}]}}`)), localKey, walfsync.ModeAlways},
		{"no local key", walfsync.ModeAlways, genesis(gentxAppState(nil, nil)), func() (crypto.PubKey, error) { return nil, errors.New("no key") }, walfsync.ModeAlways},
		{"local secp256k1 key", walfsync.ModeAlways, genesis(gentxAppState(nil, nil)), func() (crypto.PubKey, error) { return secp256k1.GenPrivKey().PubKey(), nil }, walfsync.ModeAlways},
		{"consensus validators", walfsync.ModeAlways, genesis(gentxAppState(nil, nil), cmttypes.GenesisValidator{PubKey: other, Power: 1}), localKey, walfsync.ModeAlways},
		{"core says catchup", walfsync.ModeCatchup, genesis(gentxAppState([]crypto.PubKey{local}, nil)), localKey, walfsync.ModeCatchup},
		{"state already saved", walfsync.ModeAlways, nil, localKey, walfsync.ModeAlways},
		{"genTxs alias", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"genTxs":[]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"genutil extra field", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[],"x":1},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"GENUTIL duplicate", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"GENUTIL":{"gen_txs":[]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"Staking only", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"Staking":{}}`)), localKey, walfsync.ModeAlways},
		{"Validators in staking", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"staking":{"Validators":[]}}`)), localKey, walfsync.ModeAlways},
		{"consensusPubkey alias", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"staking":{"validators":[{"consensusPubkey":{}}]}}`)), localKey, walfsync.ModeAlways},
		{"Pubkey in gentx", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{"body":{"messages":[{"@type":"` + typeMsgCreateValidator + `","PubKey":{}}]}}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"Body in gentx", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[{"Body":{}}]},"staking":{}}`)), localKey, walfsync.ModeAlways},
		{"canonical empty lists", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{"gen_txs":[]},"staking":{"validators":[]}}`)), localKey, walfsync.ModeCatchup},
		{"canonical gen_txs and validators absent", walfsync.ModeAlways, genesis(json.RawMessage(`{"genutil":{},"staking":{}}`)), localKey, walfsync.ModeCatchup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, freshGenesisDBWALFsync(tc.mode, tc.genDoc, tc.pubKey))
		})
	}
}

// gentxHome returns a server context for a node home whose genesis has no
// consensus validators and a gentx holding the local key or another key.
func gentxHome(t *testing.T, localGentx bool, mode, remoteSigner string) *server.Context {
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
	if localGentx {
		pub = pv.Key.PubKey
	}
	gen := &cmttypes.GenesisDoc{
		ChainID:         "test",
		GenesisTime:     time.Unix(1_600_000_000, 0).UTC(),
		ConsensusParams: cmttypes.DefaultConsensusParams(),
		AppState:        gentxAppState([]crypto.PubKey{pub}, nil),
	}
	require.NoError(t, gen.ValidateAndComplete())
	require.NoError(t, gen.SaveAs(cfg.GenesisFile()))

	svrCtx := server.NewDefaultContext()
	svrCtx.Config = cfg
	return svrCtx
}

// A fresh node whose genesis validators come from gentxs: "catchup" unless
// its key is in a gentx, a remote signer is set or the mode is explicit.
func TestDBWALFsyncModeFreshGentxGenesis(t *testing.T) {
	for _, tc := range []struct {
		name         string
		localGentx   bool
		mode         string
		remoteSigner string
		want         string
	}{
		{"non-validator", false, "", "", walfsync.ModeCatchup},
		{"non-validator auto", false, walfsync.ModeAuto, "", walfsync.ModeCatchup},
		{"gentx validator", true, "", "", walfsync.ModeAlways},
		{"remote signer", false, "", "tcp://127.0.0.1:26659", walfsync.ModeAlways},
		{"explicit always", false, walfsync.ModeAlways, "", walfsync.ModeAlways},
		{"explicit catchup", true, walfsync.ModeCatchup, "", walfsync.ModeCatchup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &Multiplexer{svrCtx: gentxHome(t, tc.localGentx, tc.mode, tc.remoteSigner), logger: log.NewNopLogger()}
			got, err := m.dbWALFsyncMode()
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// After InitChain the state store holds the validator set; the genesis is
// not consulted again, so a validator from a gentx keeps "always" on restart
// even if the genesis says otherwise.
func TestDBWALFsyncModeSavedStateKeepsCore(t *testing.T) {
	svrCtx := gentxHome(t, false, "", "")
	cfg := svrCtx.Config
	pv := pvm.LoadOrGenFilePV(cfg.PrivValidatorKeyFile(), cfg.PrivValidatorStateFile())
	genDoc, err := cmttypes.GenesisDocFromFile(cfg.GenesisFile())
	require.NoError(t, err)
	state, err := sm.MakeGenesisState(genDoc)
	require.NoError(t, err)
	vals := cmttypes.NewValidatorSet([]*cmttypes.Validator{cmttypes.NewValidator(pv.Key.PubKey, 10)})
	state.Validators, state.NextValidators, state.LastValidators = vals, vals.CopyIncrementProposerPriority(1), vals
	db, err := cmtcfg.DefaultDBProvider(&cmtcfg.DBContext{ID: "state", Config: cfg, Path: cfg.DBDir()})
	require.NoError(t, err)
	require.NoError(t, sm.NewStore(db, sm.StoreOptions{}).Save(state))
	require.NoError(t, db.Close())

	m := &Multiplexer{svrCtx: svrCtx, logger: log.NewNopLogger()}
	got, err := m.dbWALFsyncMode()
	require.NoError(t, err)
	require.Equal(t, walfsync.ModeAlways, got)
}
