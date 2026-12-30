//go:build !benchmarks

package app

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

func TestCountZKProofMsgs(t *testing.T) {
	create := &zkismtypes.MsgCreateInterchainSecurityModule{}
	update := &zkismtypes.MsgUpdateInterchainSecurityModule{}
	submit := &zkismtypes.MsgSubmitMessages{}
	send := &banktypes.MsgSend{}
	exec := func(msgs ...sdk.Msg) sdk.Msg {
		msg := authz.NewMsgExec(sdk.AccAddress{}, msgs)
		return &msg
	}
	many := make([]sdk.Msg, 2*appconsts.MaxZKProofMessages)
	for i := range many {
		many[i] = submit
	}

	tests := []struct {
		name string
		msgs []sdk.Msg
		want int
	}{
		{"no messages", nil, 0},
		{"unrelated messages", []sdk.Msg{send, exec(send)}, 0},
		{"every zkism message", []sdk.Msg{create, update, submit, send}, 3},
		{"inside MsgExec", []sdk.Msg{exec(create, send, update), submit}, 3},
		{"nested MsgExec is not walked", []sdk.Msg{exec(exec(create), update)}, 1},
		{"stops once past the limit", many, appconsts.MaxZKProofMessages + 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, countZKProofMsgs(tc.msgs))
		})
	}
}

// TestIcaAllowMessagesExcludeZKProofMsgs guards countZKProofMsgs, which does
// not look inside ICA packets.
func TestIcaAllowMessagesExcludeZKProofMsgs(t *testing.T) {
	for _, msg := range []sdk.Msg{
		&zkismtypes.MsgCreateInterchainSecurityModule{},
		&zkismtypes.MsgUpdateInterchainSecurityModule{},
		&zkismtypes.MsgSubmitMessages{},
	} {
		require.NotContains(t, IcaAllowMessages(), sdk.MsgTypeURL(msg))
	}
}
