package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/privval"
	"github.com/cometbft/cometbft/types"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test_getConsensusParams checks that a new genesis has the evidence params
// the governance param filter accepts. Otherwise no x/consensus
// MsgUpdateParams proposal can pass on a chain made with `init`, because the
// message restates the evidence params.
func Test_getConsensusParams(t *testing.T) {
	want := types.ConsensusParams{
		Block:     types.BlockParams{MaxBytes: appconsts.DefaultMaxBytes, MaxGas: -1},
		Evidence:  types.EvidenceParams{MaxAgeNumBlocks: appconsts.MaxAgeNumBlocks, MaxAgeDuration: appconsts.MaxAgeDuration, MaxBytes: app.EvidenceParams().MaxBytes},
		Validator: types.ValidatorParams{PubKeyTypes: []string{"ed25519"}},
		Version:   types.VersionParams{App: appconsts.Version},
		ABCI:      types.ABCIParams{VoteExtensionsEnableHeight: 0},
	}
	got := *getConsensusParams("")
	assert.Equal(t, want, got)
}

func Test_newPrintInfo(t *testing.T) {
	got, err := json.Marshal(newPrintInfo("moniker", "chain-id", "node-id", "/home"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"moniker":"moniker","chain_id":"chain-id","node_id":"node-id","home":"/home"}`, string(got))
}

func TestInitCortoV12Genesis(t *testing.T) {
	rootCmdMu.Lock()
	defer rootCmdMu.Unlock()
	for _, chain := range []string{appconsts.CortoChainID, appconsts.MochaChainID, appconsts.MainnetChainID, "other"} {
		t.Run(chain, func(t *testing.T) {
			home := t.TempDir()
			root := NewRootCmd()
			root.SetArgs([]string{"init", "validator", "--chain-id", chain, "--home", home})
			require.NoError(t, svrcmd.Execute(root, app.EnvPrefix, home))
			genesis, err := genutiltypes.AppGenesisFromFile(filepath.Join(home, "config", "genesis.json"))
			require.NoError(t, err)
			var modules app.GenesisState
			require.NoError(t, json.Unmarshal(genesis.AppState, &modules))
			var staking stakingtypes.GenesisState
			enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
			require.NoError(t, enc.Codec.UnmarshalJSON(modules[stakingtypes.ModuleName], &staking))
			require.Equal(t, appconsts.GetUnbondingTime(chain, 12), staking.Params.UnbondingTime)
			require.Equal(t, uint64(13), genesis.Consensus.Params.Version.App)
			evidence := genesis.Consensus.Params.Evidence
			if chain == appconsts.CortoChainID {
				require.Equal(t, appconsts.CortoMaxAgeDuration, evidence.MaxAgeDuration)
				require.Equal(t, int64(500), evidence.MaxAgeNumBlocks)
			} else {
				require.Equal(t, getConsensusParams("").Evidence, evidence)
			}
		})
	}
}

func TestInitConsensusKeyType(t *testing.T) {
	rootCmdMu.Lock()
	defer rootCmdMu.Unlock()
	testCases := []struct {
		name    string
		args    []string
		keyType string
		wantErr string
	}{
		{name: "default", keyType: ed25519.KeyType},
		{name: "ed25519", args: []string{"--consensus-key-type", "ed25519"}, keyType: ed25519.KeyType},
		{name: "ml_dsa_65", args: []string{"--consensus-key-type", "ml_dsa_65"}, keyType: mldsa65.KeyType},
		{name: "unknown", args: []string{"--consensus-key-type", "secp256k1"}, wantErr: "unsupported consensus key type"},
		{name: "ml_dsa_65 with recover", args: []string{"--consensus-key-type", "ml_dsa_65", "--recover"}, wantErr: "--recover"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			root := NewRootCmd()
			root.SetArgs(append([]string{"init", "validator", "--chain-id", "test", "--home", home}, tc.args...))
			err := svrcmd.Execute(root, app.EnvPrefix, home)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			pv := privval.LoadFilePV(filepath.Join(home, "config", "priv_validator_key.json"), filepath.Join(home, "data", "priv_validator_state.json"))
			require.Equal(t, tc.keyType, pv.Key.PubKey.Type())
		})
	}
}

// TestInitConsensusKeyTypeKeepsExistingKey checks that a second init never
// replaces the private validator key or its signing state.
func TestInitConsensusKeyTypeKeepsExistingKey(t *testing.T) {
	rootCmdMu.Lock()
	defer rootCmdMu.Unlock()
	testCases := []struct {
		name     string
		firstKey string
		args     []string
		wantErr  string
	}{
		{name: "ed25519 then ed25519", firstKey: ed25519.KeyType, args: []string{"--consensus-key-type", "ed25519"}},
		{name: "ml_dsa_65 then ml_dsa_65", firstKey: mldsa65.KeyType, args: []string{"--consensus-key-type", "ml_dsa_65"}},
		{name: "ed25519 then ml_dsa_65", firstKey: ed25519.KeyType, args: []string{"--consensus-key-type", "ml_dsa_65"}, wantErr: "already holds a ed25519 key"},
		{name: "ml_dsa_65 then default", firstKey: mldsa65.KeyType, wantErr: "already holds a ml_dsa_65 key"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			keyFile := filepath.Join(home, "config", "priv_validator_key.json")
			stateFile := filepath.Join(home, "data", "priv_validator_state.json")
			initArgs := []string{"init", "validator", "--chain-id", "test", "--home", home}

			root := NewRootCmd()
			root.SetArgs(append(initArgs, "--consensus-key-type", tc.firstKey))
			require.NoError(t, svrcmd.Execute(root, app.EnvPrefix, home))
			keyBefore, err := os.ReadFile(keyFile)
			require.NoError(t, err)
			stateBefore, err := os.ReadFile(stateFile)
			require.NoError(t, err)

			root = NewRootCmd()
			root.SetArgs(append(append(initArgs, "--overwrite"), tc.args...))
			err = svrcmd.Execute(root, app.EnvPrefix, home)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}

			keyAfter, err := os.ReadFile(keyFile)
			require.NoError(t, err)
			require.Equal(t, keyBefore, keyAfter)
			stateAfter, err := os.ReadFile(stateFile)
			require.NoError(t, err)
			require.Equal(t, stateBefore, stateAfter)
		})
	}
}
