package genesis_test

import (
	"encoding/json"
	"testing"

	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	minttypes "github.com/celestiaorg/celestia-app/v13/x/mint/types"
	pqaccounttypes "github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	coretypes "github.com/cometbft/cometbft/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	ibcexported "github.com/cosmos/ibc-go/v8/modules/core/exported"
	"github.com/stretchr/testify/require"
)

// TestExportBytesV11Fields checks that newer genesis fields are only exported
// for the app versions whose binaries accept them: v12 fields from app version
// 12, and v13 fields only for app version 13, which alone runs natively.
func TestExportBytesV11Fields(t *testing.T) {
	tests := []struct {
		appVersion    uint64
		wantV11Fields bool
		wantV13Fields bool
	}{
		{appVersion: 10, wantV11Fields: false},
		// The embedded v11.0.0 binary is built on v10 and rejects these fields too.
		{appVersion: 11, wantV11Fields: false},
		// The embedded v12.0.0-corto binary rejects the v13 fields.
		{appVersion: 12, wantV11Fields: true},
		{appVersion: appconsts.Version, wantV11Fields: true, wantV13Fields: true},
	}

	for _, tc := range tests {
		g := genesis.NewDefaultGenesis().
			WithAppVersion(tc.appVersion).
			WithValidators(genesis.NewDefaultValidator("validator-0"))

		bz, err := g.ExportBytes()
		require.NoError(t, err)

		var doc coretypes.GenesisDoc
		require.NoError(t, cmtjson.Unmarshal(bz, &doc))

		var appState map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(doc.AppState, &appState))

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
		for _, field := range []string{"consensus_key_rotation_history", "pending_consensus_key_rotations"} {
			_, has := stakingState[field]
			require.Equal(t, tc.wantV13Fields, has, "app version %d, staking field %s", tc.appVersion, field)
		}
		require.Contains(t, stakingState, "params", "app version %d", tc.appVersion)
		var stakingParams map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(stakingState["params"], &stakingParams))
		_, hasKeyRotationFee := stakingParams["key_rotation_fee"]
		require.Equal(t, tc.wantV13Fields, hasKeyRotationFee, "app version %d", tc.appVersion)
		require.Contains(t, stakingParams, "bond_denom", "app version %d", tc.appVersion)

		// Every embedded binary's SDK predates the ML-DSA-65 verify cost.
		var authState struct {
			Params map[string]json.RawMessage `json:"params"`
		}
		require.NoError(t, json.Unmarshal(appState[authtypes.ModuleName], &authState))
		_, hasMlDsaCost := authState.Params["sig_verify_cost_mldsa65"]
		require.Equal(t, tc.wantV13Fields, hasMlDsaCost, "app version %d", tc.appVersion)
		require.Contains(t, authState.Params, "sig_verify_cost_secp256k1", "app version %d", tc.appVersion)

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
			require.Equal(t, tc.wantV13Fields, has, "app version %d, Hyperlane field %s", tc.appVersion, field)
		}
		require.Contains(t, hyperlaneState.PostDispatch, "merkle_tree_hooks", "app version %d", tc.appVersion)

		// x/pqaccount is added in v13 and x/zkism removed; the v12 binary
		// requires a zkism section.
		if tc.appVersion >= 12 {
			_, hasPQAccount := appState[pqaccounttypes.ModuleName]
			_, hasZKISM := appState["zkism"]
			require.Equal(t, tc.wantV13Fields, hasPQAccount, "app version %d", tc.appVersion)
			require.Equal(t, !tc.wantV13Fields, hasZKISM, "app version %d", tc.appVersion)
		}
	}
}

// TestDocumentLegacyBytesAuthParams checks that the legacy genesis for app
// versions 1 to 3 omits the x/auth ML-DSA-65 verify cost, which the embedded
// v3 binary rejects.
func TestDocumentLegacyBytesAuthParams(t *testing.T) {
	g := genesis.NewDefaultGenesis().WithAppVersion(3)

	bz, err := genesis.DocumentLegacyBytes(
		map[string]json.RawMessage{},
		g.EncodingConfig(),
		g.ConsensusParams,
		g.ChainID,
		nil,
		nil,
		g.GenesisTime,
	)
	require.NoError(t, err)

	var doc struct {
		AppState map[string]json.RawMessage `json:"app_state"`
	}
	require.NoError(t, json.Unmarshal(bz, &doc))

	var authState struct {
		Params map[string]json.RawMessage `json:"params"`
	}
	require.NoError(t, json.Unmarshal(doc.AppState[authtypes.ModuleName], &authState))
	require.NotContains(t, authState.Params, "sig_verify_cost_mldsa65")
	require.Contains(t, authState.Params, "sig_verify_cost_secp256k1")
}
