package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cometbft/cometbft/privval"
	coretypes "github.com/cometbft/cometbft/types"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	genutiltypes "github.com/cosmos/cosmos-sdk/x/genutil/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

func TestGenesisConsensusKey(t *testing.T) {
	for _, tc := range []struct {
		keyType string
		flags   []string
		allowed []string
	}{
		{ed25519.KeyType, nil, []string{ed25519.KeyType}},
		{mldsa65.KeyType, []string{"--consensus-key-type", mldsa65.KeyType}, []string{ed25519.KeyType, mldsa65.KeyType}},
	} {
		t.Run(tc.keyType, func(t *testing.T) {
			dir := t.TempDir()
			init := initCmd()
			init.SetArgs([]string{"-d", dir, "-r", "../..", "--chainID", "test", "--experiment", "test"})
			require.NoError(t, init.Execute())
			cfg, err := LoadConfig(dir)
			require.NoError(t, err)
			cfg.Validators = []Instance{{Name: "validator-0", PublicIP: "192.0.2.1"}}
			require.NoError(t, cfg.Save(dir))
			cmd := generateCmd()
			cmd.SetArgs(append([]string{"-d", dir, "--build-dir", t.TempDir()}, tc.flags...))
			require.NoError(t, cmd.Execute())
			payload := filepath.Join(dir, "payload")
			doc, err := coretypes.GenesisDocFromFile(filepath.Join(payload, "genesis.json"))
			require.NoError(t, err)
			require.Equal(t, tc.allowed, doc.ConsensusParams.Validator.PubKeyTypes)
			require.Equal(t, int64(appconsts.SquareSizeUpperBound*appconsts.SquareSizeUpperBound*share.ContinuationSparseShareContentSize), doc.ConsensusParams.Block.MaxBytes)

			var state map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(doc.AppState, &state))
			var gen genutiltypes.GenesisState
			ecfg := encoding.MakeConfig(app.ModuleEncodingRegisters...)
			require.NoError(t, ecfg.Codec.UnmarshalJSON(state[genutiltypes.ModuleName], &gen))
			require.Len(t, gen.GenTxs, 1)
			tx, err := ecfg.TxConfig.TxJSONDecoder()(gen.GenTxs[0])
			require.NoError(t, err)
			msg := tx.GetMsgs()[0].(*stakingtypes.MsgCreateValidator)
			var pub cryptotypes.PubKey
			require.NoError(t, ecfg.Codec.UnpackAny(msg.Pubkey, &pub))
			val := filepath.Join(payload, "validator-0")
			pv := privval.LoadFilePV(filepath.Join(val, "priv_validator_key.json"), filepath.Join(val, "priv_validator_state.json"))
			require.Equal(t, tc.keyType, pv.Key.PubKey.Type())
			require.Equal(t, pub.Bytes(), pv.Key.PubKey.Bytes())
		})
	}
}

func TestInvalidGenesisSettingsPreservePayload(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, Config{}.Save(dir))
	payload := filepath.Join(dir, "payload")
	require.NoError(t, os.Mkdir(payload, 0o700))
	cmd := generateCmd()
	cmd.SetArgs([]string{"-d", dir, "--consensus-key-type", "bad"})
	require.ErrorContains(t, cmd.Execute(), "unsupported consensus key type")
	require.DirExists(t, payload)
}
