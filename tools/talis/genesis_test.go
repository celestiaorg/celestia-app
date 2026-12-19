package main

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
)

// Every mainnet validator must keep a non-zero voting power, and its stake must
// fit in the account balance talis gives it.
func TestGetMainnetStake(t *testing.T) {
	prev := int64(-1)
	for i := 0; i < 100; i++ {
		stake := getMainnetStake(i)
		require.GreaterOrEqual(t, stake, sdk.DefaultPowerReduction.Int64(), "validator %d would have zero voting power", i)
		require.Less(t, stake, int64(genesis.DefaultInitialBalance), "validator %d stake exceeds its balance", i)
		if prev >= 0 {
			require.LessOrEqual(t, stake, prev, "stakes must be sorted largest first")
		}
		prev = stake
	}
}
