package app

import (
	"bytes"
	"math/rand"
	"slices"
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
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
	"google.golang.org/protobuf/encoding/protowire"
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

	// The payloads below are not what a proto3 encoder writes, but the host decodes them.
	// lenient returns a CosmosTx with one MsgFundCommunityPool, changed by the given functions.
	lenient := func(coin sdk.Coin, wrapEntry func([]byte) []byte, tag []byte, wrapTx func([]byte) []byte) sdk.Msg {
		anyMsg, err := codectypes.NewAnyWithValue(fund(coin))
		require.NoError(t, err)
		entry, err := anyMsg.Marshal()
		require.NoError(t, err)
		bz := wrapTx(protowire.AppendBytes(bytes.Clone(tag), wrapEntry(entry)))
		msgs, err := icatypes.DeserializeCosmosTx(cdc, bz, icatypes.EncodingProtobuf)
		require.NoError(t, err, "the host must accept the payload")
		require.Equal(t, []sdk.Msg{fund(coin)}, msgs)
		return icaRaw(bz)
	}
	same := func(bz []byte) []byte { return bz }
	msgsTag := protowire.AppendTag(nil, cosmosTxMsgsField, protowire.BytesType)
	// An empty group in unknown field 2 of CosmosTx, and in unknown field 3 of Any.
	groupInTx := func(bz []byte) []byte { return append([]byte{0x13, 0x14}, bz...) }
	groupInEntry := func(bz []byte) []byte { return append(bytes.Clone(bz), 0x1b, 0x1c) }
	// The host keeps the low 32 bits of a field number, and the low 64 bits of a varint.
	wideTag := protowire.AppendVarint(nil, (1<<32+cosmosTxMsgsField)<<3|uint64(protowire.BytesType))
	longTag := []byte{msgsTag[0] | 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x7e}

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
		{"other denom after a group in proto ICA packet", []sdk.Msg{lenient(junk, same, msgsTag, groupInTx)}, true},
		{"other denom before a group in a proto ICA packet message", []sdk.Msg{lenient(junk, groupInEntry, msgsTag, same)}, true},
		{"other denom under a field number wider than 32 bits in proto ICA packet", []sdk.Msg{lenient(junk, same, wideTag, same)}, true},
		{"other denom under a tag longer than 64 bits in proto ICA packet", []sdk.Msg{lenient(junk, same, longTag, same)}, true},
		{"utia after a group in proto ICA packet", []sdk.Msg{lenient(utia, same, msgsTag, groupInTx)}, false},
		{"utia before a group in a proto ICA packet message", []sdk.Msg{lenient(utia, groupInEntry, msgsTag, same)}, false},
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

// TestCheckProtoDepositsMatchesHostDecoder changes the bytes of a CosmosTx at random and checks that each payload
// with which the host would fund the community pool in another denom is rejected.
func TestCheckProtoDepositsMatchesHostDecoder(t *testing.T) {
	cdc := encoding.MakeConfig(ModuleEncodingRegisters...).Codec
	addr := sdk.AccAddress("addr________________")
	junk := sdk.NewCoin("ibc/1", math.NewInt(10))
	fund := distrtypes.NewMsgFundCommunityPool(sdk.NewCoins(junk), addr.String())
	delegate := stakingtypes.NewMsgDelegate(addr.String(), sdk.ValAddress("val_________________").String(), junk)
	valid, err := icatypes.SerializeCosmosTx(cdc, []proto.Message{delegate, fund}, icatypes.EncodingProtobuf)
	require.NoError(t, err)
	// Bytes that start or end groups, and tags and lengths that a strict decoder rejects.
	inserts := [][]byte{{0x13}, {0x14}, {0x13, 0x14}, {0x1b, 0x1c}, {0x0b}, {0x0c}, {0x80}, {0x8a, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x7e}, {0x8a, 0x80, 0x80, 0x80, 0x80, 0x01}, {0x18, 0x01}}

	rng := rand.New(rand.NewSource(1))
	accepted := 0
	for range 200_000 {
		bz := bytes.Clone(valid)
		for range 1 + rng.Intn(3) {
			at := rng.Intn(len(bz) + 1)
			if rng.Intn(4) == 0 && at < len(bz) {
				bz[at] = byte(rng.Intn(256))
				continue
			}
			bz = slices.Insert(bz, at, inserts[rng.Intn(len(inserts))]...)
		}
		msgs, err := icatypes.DeserializeCosmosTx(cdc, bz, icatypes.EncodingProtobuf)
		if err != nil {
			continue
		}
		for _, msg := range msgs {
			if m, ok := msg.(*distrtypes.MsgFundCommunityPool); ok && checkDepositDenoms(m, m.Amount) != nil {
				accepted++
				require.Error(t, checkProtoDeposits(bz), "the host accepts %x", bz)
			}
		}
	}
	require.NotZero(t, accepted, "no changed payload reached the host")
}
