package ante_test

import (
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/app/ante"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/testutil/testdata"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
)

func TestTxTimeoutHeightDecorator(t *testing.T) {
	const lastCommittedHeight = 10

	testCases := []struct {
		name          string
		timeoutHeight uint64
		isCheckTx     bool
		isReCheckTx   bool
		simulate      bool
		wantErr       error
	}{
		// In CheckTx the context has the height of the last committed block,
		// so the earliest block that can include the tx is at height 11.
		{name: "CheckTx: no timeout height", timeoutHeight: 0, isCheckTx: true},
		{name: "CheckTx: timeout height is the next height", timeoutHeight: 11, isCheckTx: true},
		{name: "CheckTx: timeout height is the last committed height", timeoutHeight: 10, isCheckTx: true, wantErr: sdkerrors.ErrTxTimeoutHeight},
		{name: "CheckTx: timeout height is below the last committed height", timeoutHeight: 9, isCheckTx: true, wantErr: sdkerrors.ErrTxTimeoutHeight},
		{name: "ReCheckTx: timeout height is the next height", timeoutHeight: 11, isCheckTx: true, isReCheckTx: true},
		{name: "ReCheckTx: timeout height is the last committed height", timeoutHeight: 10, isCheckTx: true, isReCheckTx: true, wantErr: sdkerrors.ErrTxTimeoutHeight},
		// A simulation keeps the SDK's comparison.
		{name: "simulation: timeout height is the context height", timeoutHeight: 10, isCheckTx: true, simulate: true},
		{name: "simulation: timeout height is below the context height", timeoutHeight: 9, isCheckTx: true, simulate: true, wantErr: sdkerrors.ErrTxTimeoutHeight},
		// In a block the context has the height of that block.
		{name: "block: timeout height is the block height", timeoutHeight: 10},
		{name: "block: timeout height is below the block height", timeoutHeight: 9, wantErr: sdkerrors.ErrTxTimeoutHeight},
	}

	decorator := ante.NewTxTimeoutHeightDecorator()
	txConfig := encoding.MakeConfig().TxConfig

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			builder := txConfig.NewTxBuilder()
			require.NoError(t, builder.SetMsgs(testdata.NewTestMsg()))
			builder.SetTimeoutHeight(tc.timeoutHeight)

			ctx := sdk.NewContext(nil, tmproto.Header{Height: lastCommittedHeight}, tc.isCheckTx, nil).
				WithIsReCheckTx(tc.isReCheckTx).
				WithGasMeter(storetypes.NewInfiniteGasMeter())

			nextCalled := false
			next := func(ctx sdk.Context, _ sdk.Tx, _ bool) (sdk.Context, error) {
				nextCalled = true
				return ctx, nil
			}

			_, err := decorator.AnteHandle(ctx, builder.GetTx(), tc.simulate, next)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.False(t, nextCalled)
				return
			}
			require.NoError(t, err)
			require.True(t, nextCalled)
		})
	}
}
