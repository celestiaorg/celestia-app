package ante_test

import (
	"strings"
	"testing"

	storetypes "cosmossdk.io/store/types"
	ismtypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/01_interchain_security/types"
	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/ante"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	zkismtypes "github.com/celestiaorg/celestia-app/v13/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// ismMetadataHex returns hex metadata in the message-id multisig layout that
// carries sigs signatures.
func ismMetadataHex(sigs int) string {
	return "0x" + strings.Repeat("00", ante.MessageIDMultisigHeaderLen+sigs*ante.ISMSignatureLen)
}

func TestProcessMessageSignatures(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
		want     int
	}{
		{name: "empty", metadata: "", want: 0},
		{name: "prefix only", metadata: "0x", want: 0},
		{name: "short header", metadata: "0x" + strings.Repeat("00", ante.MessageIDMultisigHeaderLen-1), want: 0},
		{name: "message-id header only", metadata: ismMetadataHex(0), want: 0},
		{name: "message-id one signature", metadata: ismMetadataHex(1), want: 1},
		{name: "message-id two signatures", metadata: ismMetadataHex(2), want: 2},
		{name: "message-id partial signature fits no layout", metadata: ismMetadataHex(1) + strings.Repeat("00", ante.ISMSignatureLen-1), want: 0},
		{name: "merkle-root header only", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen), want: 0},
		{name: "merkle-root two signatures", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen+2*ante.ISMSignatureLen), want: 2},
		{name: "merkle-root partial signature fits no layout", metadata: "0x" + strings.Repeat("00", ante.MerkleRootMultisigHeaderLen+1), want: 0},
		{name: "zkism merkle proof weighs nothing", metadata: "0x" + strings.Repeat("00", zkismtypes.MerkleProofMetadataBytes), want: 0},
		{name: "no prefix", metadata: strings.Repeat("00", ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen), want: 1},
		{name: "odd hex length never decodes", metadata: ismMetadataHex(1) + "0", want: 0},
		{name: "invalid hex counts by length", metadata: "0x" + strings.Repeat("zz", ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen), want: 1},
		{name: "64,000 signatures", metadata: ismMetadataHex(64_000), want: 64_000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, ante.ProcessMessageSignatures(tc.metadata))
		})
	}
}

func TestISMSignatureGasDecorator(t *testing.T) {
	process := func(sigs int) sdk.Msg { return &hyperlanetypes.MsgProcessMessage{Metadata: ismMetadataHex(sigs)} }
	execWith := func(msgs ...sdk.Msg) sdk.Msg {
		exec := authz.NewMsgExec(sdk.AccAddress{}, msgs)
		return &exec
	}
	const rate = uint64(ismtypes.GasPerSignatureRecovery)
	fullBudget := uint64(appconsts.MaxISMSignatures) * rate

	tests := []struct {
		name     string
		msgs     []sdk.Msg
		gasLimit uint64
		simulate bool
		wantErr  bool
	}{
		{name: "no hyperlane messages", msgs: []sdk.Msg{&banktypes.MsgSend{}}, gasLimit: 0},
		{name: "no signatures", msgs: []sdk.Msg{process(0)}, gasLimit: 0},
		{name: "aggregation metadata weighs nothing", msgs: []sdk.Msg{&hyperlanetypes.MsgProcessMessage{Metadata: "0x" + strings.Repeat("00", 255*8+ante.MessageIDMultisigHeaderLen+ante.ISMSignatureLen)}}, gasLimit: 0},
		{name: "one signature covered", msgs: []sdk.Msg{process(1)}, gasLimit: rate},
		{name: "one signature not covered", msgs: []sdk.Msg{process(1)}, gasLimit: rate - 1, wantErr: true},
		{name: "several messages covered", msgs: []sdk.Msg{process(3), &banktypes.MsgSend{}, process(4)}, gasLimit: 7 * rate},
		{name: "several messages not covered", msgs: []sdk.Msg{process(3), &banktypes.MsgSend{}, process(4)}, gasLimit: 7*rate - 1, wantErr: true},
		{name: "authz covered", msgs: []sdk.Msg{execWith(process(3), &banktypes.MsgSend{}, process(4))}, gasLimit: 7 * rate},
		{name: "authz not covered", msgs: []sdk.Msg{execWith(process(3), &banktypes.MsgSend{}, process(4))}, gasLimit: 7*rate - 1, wantErr: true},
		{name: "authz skips nested exec", msgs: []sdk.Msg{execWith(execWith(process(5)), process(2))}, gasLimit: 2 * rate},
		{name: "full block budget covered", msgs: []sdk.Msg{process(appconsts.MaxISMSignatures)}, gasLimit: fullBudget},
		{name: "full block budget with a gas limit that only covers the tx bytes", msgs: []sdk.Msg{process(appconsts.MaxISMSignatures)}, gasLimit: 5_000_000, wantErr: true},
		{name: "simulation has no gas limit", msgs: []sdk.Msg{process(appconsts.MaxISMSignatures)}, gasLimit: 0, simulate: true},
	}

	decorator := ante.NewISMSignatureGasDecorator()
	cdc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			txBuilder := cdc.TxConfig.NewTxBuilder()
			require.NoError(t, txBuilder.SetMsgs(tc.msgs...))
			txBuilder.SetGasLimit(tc.gasLimit)
			ctx := sdk.Context{}.WithGasMeter(storetypes.NewInfiniteGasMeter())
			nextCalled := false

			gotCtx, err := decorator.AnteHandle(ctx, txBuilder.GetTx(), tc.simulate, func(ctx sdk.Context, _ sdk.Tx, simulate bool) (sdk.Context, error) {
				nextCalled = true
				require.Equal(t, tc.simulate, simulate)
				return ctx, nil
			})

			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrOutOfGas)
				require.False(t, nextCalled)
			} else {
				require.NoError(t, err)
				require.True(t, nextCalled)
			}
			// hyperlane-cosmos charges for each recovery, so the decorator must not.
			require.Zero(t, gotCtx.GasMeter().GasConsumed())
		})
	}
}
