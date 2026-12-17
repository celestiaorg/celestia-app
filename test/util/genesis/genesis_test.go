package genesis_test

import (
	"encoding/json"
	"testing"

<<<<<<< HEAD
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/test/util/genesis"
	minttypes "github.com/celestiaorg/celestia-app/v12/x/mint/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v12/x/zkism/types"
=======
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	minttypes "github.com/celestiaorg/celestia-app/v13/x/mint/types"
>>>>>>> 53008b0 (test(hyperlane): [high] integrate and exercise composed hooks (#8956))
	cmtjson "github.com/cometbft/cometbft/libs/json"
	coretypes "github.com/cometbft/cometbft/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	"github.com/stretchr/testify/require"
)

<<<<<<< HEAD
// TestExportBytesV11Fields checks that the newer zkism, mint, distribution and
// ibc channel genesis fields are only exported for app version 12 and above,
// since the embedded v3-v11 binaries reject them as unknown.
=======
// TestExportBytesV11Fields checks that newer genesis fields are only exported
// for app version 12 and above, since the embedded v3-v11 binaries reject them.
>>>>>>> 53008b0 (test(hyperlane): [high] integrate and exercise composed hooks (#8956))
func TestExportBytesV11Fields(t *testing.T) {
	tests := []struct {
		appVersion    uint64
		wantV11Fields bool
	}{
		{appVersion: 10, wantV11Fields: false},
		// The embedded v11.0.0 binary is built on v10 and rejects these fields too.
		{appVersion: 11, wantV11Fields: false},
		{appVersion: 12, wantV11Fields: true},
		{appVersion: appconsts.Version, wantV11Fields: true},
	}

	for _, tc := range tests {
		g := genesis.NewDefaultGenesis().
			WithAppVersion(tc.appVersion).
			WithValidators(genesis.NewDefaultValidator("validator-0")).
			WithModifiers(seedZkism)

		bz, err := g.ExportBytes()
		require.NoError(t, err)

		var doc coretypes.GenesisDoc
		require.NoError(t, cmtjson.Unmarshal(bz, &doc))

		var appState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(doc.AppState, &appState))

		var zkismState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(appState[zkismtypes.ModuleName], &zkismState))

		for _, field := range []string{"tree_states", "state_root_history", "tree_state_history"} {
			_, has := zkismState[field]
			require.Equal(t, tc.wantV11Fields, has, "app version %d, field %s", tc.appVersion, field)
		}
		require.Contains(t, zkismState, "isms", "app version %d", tc.appVersion)

		var isms []map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(zkismState["isms"], &isms))
		require.Len(t, isms, 1, "app version %d", tc.appVersion)
		for _, field := range []string{"root_history_size", "state_height"} {
			_, has := isms[0][field]
			require.Equal(t, tc.wantV11Fields, has, "app version %d, ism field %s", tc.appVersion, field)
		}
		require.Contains(t, zkismState, "submissions", "app version %d", tc.appVersion)

		var mintState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(appState[minttypes.ModuleName], &mintState))

		_, hasMinter := mintState["minter"]
		_, hasGenesisTime := mintState["genesis_time"]
		require.Equal(t, tc.wantV11Fields, hasMinter, "app version %d", tc.appVersion)
		require.Equal(t, tc.wantV11Fields, hasGenesisTime, "app version %d", tc.appVersion)
		require.Contains(t, mintState, "bond_denom", "app version %d", tc.appVersion)

		var distrState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(appState[distrtypes.ModuleName], &distrState))
		_, hasUserRewards := distrState["user_outstanding_rewards"]
		require.Equal(t, tc.wantV11Fields, hasUserRewards, "app version %d", tc.appVersion)
		require.Contains(t, distrState, "fee_pool", "app version %d", tc.appVersion)

		var stakingState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(appState[stakingtypes.ModuleName], &stakingState))
		for _, field := range []string{"last_unbonding_id", "unbonding_ids"} {
			_, has := stakingState[field]
			require.Equal(t, tc.wantV11Fields, has, "app version %d, staking field %s", tc.appVersion, field)
		}
		require.Contains(t, stakingState, "params", "app version %d", tc.appVersion)

		var ibcState struct {
			ChannelGenesis map[string]json.RawMessage `json:"channel_genesis"`
		}
		require.NoError(t, json.Unmarshal(appState[ibcexported.ModuleName], &ibcState))
		for _, field := range []string{"upgrades", "counterparty_upgrades", "error_receipts", "pruning_sequence_starts", "recv_start_sequences"} {
			_, has := ibcState.ChannelGenesis[field]
			require.Equal(t, tc.wantV11Fields, has, "app version %d, ibc channel field %s", tc.appVersion, field)
		}
		require.Contains(t, ibcState.ChannelGenesis, "channels", "app version %d", tc.appVersion)

		var hyperlaneState struct {
			PostDispatch map[string]json.RawMessage `json:"post_dispatch_genesis"`
		}
		require.NoError(t, json.Unmarshal(appState[hyperlanetypes.ModuleName], &hyperlaneState))
		for _, field := range []string{"aggregation_hooks", "rate_limited_hooks", "token_rate_limits", "pausable_hooks"} {
			_, has := hyperlaneState.PostDispatch[field]
			require.Equal(t, tc.wantV11Fields, has, "app version %d, Hyperlane field %s", tc.appVersion, field)
		}
		require.Contains(t, hyperlaneState.PostDispatch, "merkle_tree_hooks", "app version %d", tc.appVersion)
	}
}

// seedZkism adds one ISM to the zkism genesis state so the export covers the per-ISM fields.
func seedZkism(state map[string]json.RawMessage) map[string]json.RawMessage {
	var zkismState map[string]json.RawMessage
	if err := json.Unmarshal(state[zkismtypes.ModuleName], &zkismState); err != nil {
		panic(err)
	}
	zkismState["isms"] = json.RawMessage(`[{"id":"0x726f757465725f69736d000000000000000000000000002a0000000000000001","owner":"","state":"AA==","merkle_tree_address":"AA==","groth16_vkey":"AA==","state_transition_vkey":"AA==","state_membership_vkey":"AA==","root_history_size":64,"state_height":"7"}]`)
	bz, err := json.Marshal(zkismState)
	if err != nil {
		panic(err)
	}
	state[zkismtypes.ModuleName] = bz
	return state
}
