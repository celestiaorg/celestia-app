package ante

import (
	"errors"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/stretchr/testify/require"
)

// fakeSettlementKeeper records settlement calls and consumes settlementGas
// from the gas meter it is given.
type fakeSettlementKeeper struct {
	calls         int
	settlementGas storetypes.Gas
	err           error
}

func (f *fakeSettlementKeeper) SettlePayForFibre(ctx sdk.Context, _ *fibretypes.MsgPayForFibre) error {
	f.calls++
	ctx.GasMeter().ConsumeGas(f.settlementGas, "settlement")
	return f.err
}

func TestFibreSettlementDecoratorSettlesOutsideTheMempool(t *testing.T) {
	const settlementGas = 5_000
	pffTx := mockTx{msgs: []sdk.Msg{newPayForFibreMsgWithSignatures(1)}}

	tests := map[string]struct {
		execMode  sdk.ExecMode
		isCheckTx bool
		simulate  bool
	}{
		"prepare proposal": {execMode: sdk.ExecModePrepareProposal},
		"process proposal": {execMode: sdk.ExecModeProcessProposal},
		"finalize":         {execMode: sdk.ExecModeFinalize},
		"simulation":       {execMode: sdk.ExecModeSimulate, isCheckTx: true, simulate: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			keeper := &fakeSettlementKeeper{settlementGas: settlementGas}
			decorator := NewFibreSettlementDecorator(keeper)
			ctx := sdk.Context{}.
				WithGasMeter(storetypes.NewGasMeter(settlementGas + appconsts.PayForFibreMsgPhaseGas)).
				WithExecMode(tc.execMode).
				WithIsCheckTx(tc.isCheckTx)
			nextCalled := false

			gotCtx, err := decorator.AnteHandle(ctx, pffTx, tc.simulate, nextRecorder(&nextCalled))

			require.NoError(t, err)
			require.True(t, nextCalled)
			require.Equal(t, 1, keeper.calls)
			// Settlement is paid for by the tx.
			require.EqualValues(t, settlementGas, gotCtx.GasMeter().GasConsumed())
		})
	}
}

func TestFibreSettlementDecoratorSkipsMempoolModesAndOtherTxs(t *testing.T) {
	pffTx := mockTx{msgs: []sdk.Msg{newPayForFibreMsgWithSignatures(1)}}

	tests := map[string]struct {
		tx        sdk.Tx
		execMode  sdk.ExecMode
		isCheckTx bool
	}{
		"check tx": {
			tx:        pffTx,
			execMode:  sdk.ExecModeCheck,
			isCheckTx: true,
		},
		"recheck tx": {
			tx:        pffTx,
			execMode:  sdk.ExecModeReCheck,
			isCheckTx: true,
		},
		"tx without messages": {
			tx:       mockTx{},
			execMode: sdk.ExecModeFinalize,
		},
		"tx with a single non-PFF message": {
			tx:       mockTx{msgs: []sdk.Msg{&fibretypes.MsgDepositToEscrow{}}},
			execMode: sdk.ExecModeFinalize,
		},
		"tx with multiple messages": {
			tx:       mockTx{msgs: []sdk.Msg{newPayForFibreMsgWithSignatures(1), newPayForFibreMsgWithSignatures(1)}},
			execMode: sdk.ExecModeFinalize,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			keeper := &fakeSettlementKeeper{err: errors.New("settlement must not run")}
			decorator := NewFibreSettlementDecorator(keeper)
			ctx := sdk.Context{}.
				WithGasMeter(storetypes.NewGasMeter(0)).
				WithExecMode(tc.execMode).
				WithIsCheckTx(tc.isCheckTx)
			nextCalled := false

			_, err := decorator.AnteHandle(ctx, tc.tx, false, nextRecorder(&nextCalled))

			require.NoError(t, err)
			require.True(t, nextCalled)
			require.Zero(t, keeper.calls)
		})
	}
}

func TestFibreSettlementDecoratorReturnsTheSettlementError(t *testing.T) {
	expectedErr := errors.New("insufficient balance in escrow account")
	keeper := &fakeSettlementKeeper{err: expectedErr}
	decorator := NewFibreSettlementDecorator(keeper)
	ctx := sdk.Context{}.
		WithGasMeter(storetypes.NewGasMeter(1_000_000)).
		WithExecMode(sdk.ExecModeFinalize)
	nextCalled := false

	_, err := decorator.AnteHandle(ctx, mockTx{msgs: []sdk.Msg{newPayForFibreMsgWithSignatures(1)}}, false, nextRecorder(&nextCalled))

	require.ErrorIs(t, err, expectedErr)
	require.False(t, nextCalled)
}

// A tx must keep enough gas for the message phase that FinalizeBlock runs
// after the ante handler. Simulation runs with an unlimited meter and skips
// the check.
func TestFibreSettlementDecoratorRequiresGasForTheMessagePhase(t *testing.T) {
	const settlementGas = 5_000
	pffTx := mockTx{msgs: []sdk.Msg{newPayForFibreMsgWithSignatures(1)}}

	tests := map[string]struct {
		gasLimit storetypes.Gas
		simulate bool
		wantErr  bool
	}{
		"exactly enough gas": {
			gasLimit: settlementGas + appconsts.PayForFibreMsgPhaseGas,
		},
		"one gas short": {
			gasLimit: settlementGas + appconsts.PayForFibreMsgPhaseGas - 1,
			wantErr:  true,
		},
		"simulation with no gas left": {
			gasLimit: settlementGas,
			simulate: true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			keeper := &fakeSettlementKeeper{settlementGas: settlementGas}
			decorator := NewFibreSettlementDecorator(keeper)
			ctx := sdk.Context{}.
				WithGasMeter(storetypes.NewGasMeter(tc.gasLimit)).
				WithExecMode(sdk.ExecModeFinalize)
			nextCalled := false

			_, err := decorator.AnteHandle(ctx, pffTx, tc.simulate, nextRecorder(&nextCalled))

			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrOutOfGas)
				require.False(t, nextCalled)
				return
			}
			require.NoError(t, err)
			require.True(t, nextCalled)
		})
	}
}
