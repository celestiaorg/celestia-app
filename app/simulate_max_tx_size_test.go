package app

import (
	"testing"

	apperr "github.com/celestiaorg/celestia-app/v11/app/errors"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

func TestSimulateWithMaxTxSize(t *testing.T) {
	var called bool
	next := func([]byte) (sdk.GasInfo, *sdk.Result, error) {
		called = true
		return sdk.GasInfo{GasUsed: 1}, &sdk.Result{}, nil
	}
	simulate := simulateWithMaxTxSize(next)

	t.Run("a tx of MaxTxSize bytes reaches simulate", func(t *testing.T) {
		called = false
		gasInfo, _, err := simulate(make([]byte, appconsts.MaxTxSize))
		require.NoError(t, err)
		require.Equal(t, uint64(1), gasInfo.GasUsed)
		require.True(t, called)
	})

	t.Run("a larger tx is rejected before simulate", func(t *testing.T) {
		called = false
		_, res, err := simulate(make([]byte, appconsts.MaxTxSize+1))
		require.ErrorIs(t, err, apperr.ErrTxExceedsMaxSize)
		require.Nil(t, res)
		require.False(t, called, "an oversized tx must not reach simulate")
	})
}

func TestIsSimulateQueryPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/app/simulate":                       true,
		"app/simulate":                        true,
		"/app/simulate/extra":                 true,
		"/app/version":                        false,
		"/app":                                false,
		"/custom/simulate":                    false,
		"":                                    false,
		"/cosmos.tx.v1beta1.Service/Simulate": false,
	} {
		require.Equal(t, want, isSimulateQueryPath(path), path)
	}
}
