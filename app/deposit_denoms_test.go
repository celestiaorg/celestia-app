package app

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

func TestValidateDeterministicMsgsDepositDenoms(t *testing.T) {
	addr := sdk.AccAddress("addr________________")
	val := sdk.ValAddress("val_________________").String()
	utia := sdk.NewCoin(appconsts.BondDenom, math.NewInt(10))
	junk := sdk.NewCoin("ibc/0000000000000000000000000000000000000000000000000000000000000001", math.NewInt(10))

	fund := func(coins ...sdk.Coin) sdk.Msg {
		return distrtypes.NewMsgFundCommunityPool(sdk.NewCoins(coins...), addr.String())
	}
	deposit := func(coins ...sdk.Coin) sdk.Msg {
		return distrtypes.NewMsgDepositValidatorRewardsPool(addr.String(), val, sdk.NewCoins(coins...))
	}
	exec := func(msg sdk.Msg) sdk.Msg {
		m := authz.NewMsgExec(addr, []sdk.Msg{msg})
		return &m
	}
	proposal := func(msg sdk.Msg) sdk.Msg {
		m, err := govv1.NewMsgSubmitProposal([]sdk.Msg{msg}, nil, addr.String(), "", "title", "summary", false)
		require.NoError(t, err)
		return m
	}

	testCases := []struct {
		name    string
		msgs    []sdk.Msg
		wantErr bool
	}{
		{"fund community pool with utia", []sdk.Msg{fund(utia)}, false},
		{"fund community pool with another denom", []sdk.Msg{fund(junk)}, true},
		{"fund community pool with utia and another denom", []sdk.Msg{fund(utia, junk)}, true},
		{"deposit validator rewards pool with utia", []sdk.Msg{deposit(utia)}, false},
		{"deposit validator rewards pool with another denom", []sdk.Msg{deposit(junk)}, true},
		{"deposit validator rewards pool with utia and another denom", []sdk.Msg{deposit(utia, junk)}, true},
		{"other denom after an allowed message", []sdk.Msg{fund(utia), deposit(junk)}, true},
		{"other denom in MsgExec", []sdk.Msg{exec(deposit(junk))}, true},
		{"utia in MsgExec", []sdk.Msg{exec(deposit(utia))}, false},
		{"other denom in MsgSubmitProposal", []sdk.Msg{proposal(fund(junk))}, true},
		{"MsgSend with another denom", []sdk.Msg{banktypes.NewMsgSend(addr, addr, sdk.NewCoins(junk))}, false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateDeterministicMsgs(msgsTx{msgs: tc.msgs})
			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrInvalidRequest)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
