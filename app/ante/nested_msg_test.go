package ante_test

import (
	"testing"

	hyperlanetypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/ante"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	blobtypes "github.com/celestiaorg/celestia-app/v12/x/blob/types"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v12/x/zkism/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	"github.com/stretchr/testify/require"
)

func TestNestedMsgDecorator(t *testing.T) {
	msgExec := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&banktypes.MsgSend{}})
	nestedMsgExec := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&msgExec})
	nestedMsgPayForBlobs := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&blobtypes.MsgPayForBlobs{}})
	nestedMsgPayForFibre := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&fibretypes.MsgPayForFibre{}})
	nestedMsgPaymentPromiseTimeout := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&fibretypes.MsgPaymentPromiseTimeout{}})
	nestedMsgDepositToEscrow := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&fibretypes.MsgDepositToEscrow{}})
	nestedMsgRequestWithdrawal := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&fibretypes.MsgRequestWithdrawal{}})

	proposalWithMsgSend := newMsgSubmitProposal(t, &banktypes.MsgSend{})
	proposalWithMsgExec := newMsgSubmitProposal(t, &msgExec)
	proposalWithNestedProposal := newMsgSubmitProposal(t, newMsgSubmitProposal(t, &banktypes.MsgSend{}))
	proposalWithPayForBlobs := newMsgSubmitProposal(t, &blobtypes.MsgPayForBlobs{})
	proposalWithPayForFibre := newMsgSubmitProposal(t, &fibretypes.MsgPayForFibre{})
	proposalWithZKProof := newMsgSubmitProposal(t, &zkismtypes.MsgUpdateInterchainSecurityModule{})
	proposalWithISMCreation := newMsgSubmitProposal(t, &zkismtypes.MsgCreateInterchainSecurityModule{})
	proposalWithVerifyingKeyUpdate := newMsgSubmitProposal(t, &zkismtypes.MsgUpdateVerifyingKeys{})
	msgExecWithISMCreation := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&zkismtypes.MsgCreateInterchainSecurityModule{}})
	proposalWithProcessMessage := newMsgSubmitProposal(t, &hyperlanetypes.MsgProcessMessage{})
	msgExecWithProcessMessage := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&hyperlanetypes.MsgProcessMessage{}})
	proposalWithRecvPacket := newMsgSubmitProposal(t, &channeltypes.MsgRecvPacket{})
	msgExecWithRecvPacket := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&channeltypes.MsgRecvPacket{}})
	msgExecWithProposal := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{newMsgSubmitProposal(t, &banktypes.MsgSend{})})
	msgExecWithChangePubKey := authz.NewMsgExec(sdk.AccAddress{}, []sdk.Msg{&authtypes.MsgChangePubKey{}})
	proposalWithChangePubKey := newMsgSubmitProposal(t, &authtypes.MsgChangePubKey{})

	tests := []struct {
		name    string
		msg     sdk.Msg
		wantErr error
	}{
		{
			name:    "Accept msgExec",
			msg:     &msgExec,
			wantErr: nil,
		},
		{
			name:    "Reject nestedMsgExec",
			msg:     &nestedMsgExec,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject nestedMsgPayForBlobs",
			msg:     &nestedMsgPayForBlobs,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject nestedMsgPayForFibre",
			msg:     &nestedMsgPayForFibre,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject nestedMsgPaymentPromiseTimeout",
			msg:     &nestedMsgPaymentPromiseTimeout,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject nestedMsgDepositToEscrow",
			msg:     &nestedMsgDepositToEscrow,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject nestedMsgRequestWithdrawal",
			msg:     &nestedMsgRequestWithdrawal,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Accept top-level MsgPayForBlobs",
			msg:     &blobtypes.MsgPayForBlobs{},
			wantErr: nil,
		},
		{
			name:    "Accept top-level MsgPayForFibre",
			msg:     &fibretypes.MsgPayForFibre{},
			wantErr: nil,
		},
		{
			name:    "Accept proposal with MsgSend",
			msg:     proposalWithMsgSend,
			wantErr: nil,
		},
		{
			name:    "Reject proposal with MsgPayForBlobs",
			msg:     proposalWithPayForBlobs,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with MsgPayForFibre",
			msg:     proposalWithPayForFibre,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with ZK proof",
			msg:     proposalWithZKProof,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with verifying-key pairing work",
			msg:     proposalWithISMCreation,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with verifying-key rotation pairing work",
			msg:     proposalWithVerifyingKeyUpdate,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name: "Accept authz with budgeted verifying-key pairing work",
			msg:  &msgExecWithISMCreation,
		},
		{
			name:    "Reject proposal with Hyperlane MsgProcessMessage",
			msg:     proposalWithProcessMessage,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name: "Accept authz with budgeted Hyperlane MsgProcessMessage",
			msg:  &msgExecWithProcessMessage,
		},
		{
			name:    "Reject proposal with MsgRecvPacket",
			msg:     proposalWithRecvPacket,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name: "Accept authz with budgeted MsgRecvPacket",
			msg:  &msgExecWithRecvPacket,
		},
		{
			name:    "Reject proposal with MsgExec",
			msg:     proposalWithMsgExec,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with nested proposal",
			msg:     proposalWithNestedProposal,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject MsgExec with proposal",
			msg:     &msgExecWithProposal,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Accept MsgChangePubKey",
			msg:     &authtypes.MsgChangePubKey{},
			wantErr: nil,
		},
		{
			name:    "Reject MsgExec with MsgChangePubKey",
			msg:     &msgExecWithChangePubKey,
			wantErr: sdkerrors.ErrNotSupported,
		},
		{
			name:    "Reject proposal with MsgChangePubKey",
			msg:     proposalWithChangePubKey,
			wantErr: sdkerrors.ErrNotSupported,
		},
	}

	decorator := ante.NewNestedMsgDecorator()
	cdc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	anteHandler := sdk.ChainAnteDecorators(decorator)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Setup
			ctx := sdk.NewContext(nil, tmproto.Header{}, true, nil)
			txBuilder := cdc.TxConfig.NewTxBuilder()
			require.NoError(t, txBuilder.SetMsgs(tc.msg))

			// Run the ante handler
			_, err := anteHandler(ctx, txBuilder.GetTx(), false)
			if tc.wantErr != nil {
				require.Error(t, err)
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// newMsgSubmitProposal creates a proposal from msgs.
func newMsgSubmitProposal(t *testing.T, msgs ...sdk.Msg) *govv1.MsgSubmitProposal {
	t.Helper()
	proposal := &govv1.MsgSubmitProposal{}
	require.NoError(t, proposal.SetMsgs(msgs))
	return proposal
}
