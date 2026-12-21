package app

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/cosmos/gogoproto/proto"
	icatypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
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
	cdc := encoding.MakeConfig(ModuleEncodingRegisters...).Codec
	// ica wraps msg in a MsgRecvPacket that the ICA host executes, encoded with enc.
	icaRaw := func(bz []byte) sdk.Msg {
		data := icatypes.InterchainAccountPacketData{Type: icatypes.EXECUTE_TX, Data: bz}
		packet := channeltypes.NewPacket(data.GetBytes(), 1, "icacontroller-test", "channel-0", icatypes.HostPortID, "channel-1", clienttypes.ZeroHeight(), 0)
		return channeltypes.NewMsgRecvPacket(packet, nil, clienttypes.ZeroHeight(), "signer")
	}
	ica := func(enc string, msgs ...proto.Message) sdk.Msg {
		bz, err := icatypes.SerializeCosmosTx(cdc, msgs, enc)
		require.NoError(t, err)
		return icaRaw(bz)
	}
	delegate := stakingtypes.NewMsgDelegate(addr.String(), val, utia)
	escaped := []byte(`{"messages":[{"@type":"/cosmos.distribution.v1beta1.\u004dsgFundCommunityPool","amount":[{"denom":"` + junk.Denom + `","amount":"10"}],"depositor":"` + addr.String() + `"}]}`)
	var escapedTx icatypes.CosmosTx
	require.NoError(t, cdc.UnmarshalJSON(escaped, &escapedTx), "the host must accept the escaped payload")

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
		{"other denom in proto ICA packet", []sdk.Msg{ica(icatypes.EncodingProtobuf, fund(junk))}, true},
		{"other denom in proto3json ICA packet", []sdk.Msg{ica(icatypes.EncodingProto3JSON, fund(junk))}, true},
		{"other denom in proto3json ICA packet with an escaped type URL", []sdk.Msg{icaRaw(escaped)}, true},
		{"other denom after MsgDelegate in proto ICA packet", []sdk.Msg{ica(icatypes.EncodingProtobuf, delegate, fund(junk))}, true},
		{"other denom after MsgDelegate in proto3json ICA packet", []sdk.Msg{ica(icatypes.EncodingProto3JSON, delegate, fund(junk))}, true},
		{"utia in proto ICA packet", []sdk.Msg{ica(icatypes.EncodingProtobuf, fund(utia))}, false},
		{"utia in proto3json ICA packet", []sdk.Msg{ica(icatypes.EncodingProto3JSON, fund(utia))}, false},
		{"MsgSend with another denom in ICA packet", []sdk.Msg{ica(icatypes.EncodingProtobuf, banktypes.NewMsgSend(addr, addr, sdk.NewCoins(junk)))}, false},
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
