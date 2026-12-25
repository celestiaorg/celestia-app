package app

import (
	"testing"

	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

func TestValidateDeterministicMsgsVestingAccount(t *testing.T) {
	addr := sdk.AccAddress("addr________________")
	create := &vestingtypes.MsgCreateVestingAccount{}
	exec := authz.NewMsgExec(addr, []sdk.Msg{create})
	proposal, err := govv1.NewMsgSubmitProposal([]sdk.Msg{create}, nil, addr.String(), "", "title", "summary", false)
	require.NoError(t, err)

	for name, msgs := range map[string][]sdk.Msg{
		"top level":             {create},
		"after another message": {&banktypes.MsgSend{}, create},
		"in MsgExec":            {&exec},
		"in MsgSubmitProposal":  {proposal},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, validateDeterministicMsgs(msgsTx{msgs: msgs}), sdkerrors.ErrNotSupported)
		})
	}
	require.NoError(t, validateDeterministicMsgs(msgsTx{msgs: []sdk.Msg{&banktypes.MsgSend{}}}))
}
