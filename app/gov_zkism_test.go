package app

import (
	"testing"

	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

func TestValidateNoGovZKISMMsgs(t *testing.T) {
	proposal := func(inner ...sdk.Msg) sdk.Msg {
		msg, err := govv1.NewMsgSubmitProposal(inner, nil, "", "", "title", "summary", false)
		require.NoError(t, err)
		return msg
	}
	create := &zkismtypes.MsgCreateInterchainSecurityModule{}
	send := &banktypes.MsgSend{}

	testCases := []struct {
		name    string
		msgs    []sdk.Msg
		wantErr bool
	}{
		{"create in proposal", []sdk.Msg{proposal(create)}, true},
		{"update in proposal", []sdk.Msg{proposal(&zkismtypes.MsgUpdateInterchainSecurityModule{})}, true},
		{"submit messages in proposal", []sdk.Msg{proposal(&zkismtypes.MsgSubmitMessages{})}, true},
		{"last inner message", []sdk.Msg{proposal(send, create)}, true},
		{"second proposal in tx", []sdk.Msg{proposal(send), proposal(create)}, true},
		{"top-level create", []sdk.Msg{create}, false},
		{"other proposal", []sdk.Msg{proposal(send)}, false},
		{"empty proposal", []sdk.Msg{proposal()}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateNoGovZKISMMsgs(msgsTx{msgs: tc.msgs})
			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrNotSupported)
				return
			}
			require.NoError(t, err)
		})
	}
}
