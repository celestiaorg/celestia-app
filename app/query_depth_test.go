package app

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/gogoproto/proto"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// nestBytes wraps inner in levels length-delimited fields with number num.
// It builds the bytes from the inside out, so the cost is linear in levels.
func nestBytes(inner []byte, num protowire.Number, levels int) []byte {
	sizes := make([]int, levels+1)
	sizes[0] = len(inner)
	for i := 1; i <= levels; i++ {
		sizes[i] = protowire.SizeTag(num) + protowire.SizeBytes(sizes[i-1])
	}
	out := make([]byte, 0, sizes[levels])
	for i := levels; i >= 1; i-- {
		out = protowire.AppendTag(out, num, protowire.BytesType)
		out = protowire.AppendVarint(out, uint64(sizes[i-1]))
	}
	return append(out, inner...)
}

func TestCheckRequestDepth(t *testing.T) {
	registry := encoding.MakeConfig(ModuleEncodingRegisters...).InterfaceRegistry
	descriptor := func(name protoreflect.FullName) protoreflect.MessageDescriptor {
		desc, err := registry.FindDescriptorByName(name)
		require.NoError(t, err)
		return desc.(protoreflect.MessageDescriptor)
	}
	modeInfo := descriptor("cosmos.tx.v1beta1.ModeInfo")
	// ModeInfo.multi and ModeInfo.Multi.mode_infos are both field 2, so each
	// wrapping adds one message level: ModeInfo, Multi, ModeInfo, ...
	chain := func(levels int) []byte { return nestBytes(nil, 2, levels-1) }

	require.NoError(t, checkRequestDepth(registry, chain(maxQueryRequestDepth), modeInfo))
	require.ErrorIs(t, checkRequestDepth(registry, chain(maxQueryRequestDepth+1), modeInfo), errQueryTooDeep)

	// Unknown fields are not followed: the decoders skip them without recursion.
	unknown := nestBytes(nil, 99, 1_000)
	require.NoError(t, checkRequestDepth(registry, unknown, modeInfo))

	// Malformed bytes are rejected.
	require.Error(t, checkRequestDepth(registry, []byte{0x12, 0x05, 0x00}, modeInfo))

	// Any values are followed when their type resolves.
	anyChain := func(typeURL string, levels int) []byte {
		bz := chain(levels)
		anyBz, err := proto.Marshal(&codectypes.Any{TypeUrl: typeURL, Value: bz})
		require.NoError(t, err)
		return anyBz
	}
	anyDesc := descriptor("google.protobuf.Any")
	require.NoError(t, checkRequestDepth(registry, anyChain("/cosmos.tx.v1beta1.ModeInfo", maxQueryRequestDepth-1), anyDesc))
	require.ErrorIs(t, checkRequestDepth(registry, anyChain("/cosmos.tx.v1beta1.ModeInfo", maxQueryRequestDepth), anyDesc), errQueryTooDeep)
	// An Any of a type that does not resolve cannot be unpacked, so it is not decoded.
	require.NoError(t, checkRequestDepth(registry, anyChain("/unknown.Type", maxQueryRequestDepth), anyDesc))

	// TxRaw.auth_info_bytes holds an encoded AuthInfo.
	authInfo, err := proto.Marshal(&txtypes.AuthInfo{SignerInfos: []*txtypes.SignerInfo{{}}})
	require.NoError(t, err)
	// AuthInfo.signer_infos = 1, SignerInfo.mode_info = 2.
	deepAuthInfo := append(protowire.AppendTag(nil, 1, protowire.BytesType), protowire.AppendBytes(nil,
		append(protowire.AppendTag(nil, 2, protowire.BytesType), protowire.AppendBytes(nil, chain(maxQueryRequestDepth))...))...)
	txRaw := descriptor("cosmos.tx.v1beta1.TxRaw")
	raw := func(authInfo []byte) []byte {
		bz, err := proto.Marshal(&txtypes.TxRaw{AuthInfoBytes: authInfo})
		require.NoError(t, err)
		return bz
	}
	require.NoError(t, checkRequestDepth(registry, raw(authInfo), txRaw))
	require.ErrorIs(t, checkRequestDepth(registry, raw(deepAuthInfo), txRaw), errQueryTooDeep)
}

func TestRequestDescriptor(t *testing.T) {
	registry := encoding.MakeConfig(ModuleEncodingRegisters...).InterfaceRegistry
	md := requestDescriptor(registry, "/cosmos.tx.v1beta1.Service/Simulate")
	require.NotNil(t, md)
	require.Equal(t, protoreflect.FullName("cosmos.tx.v1beta1.SimulateRequest"), md.FullName())
	for _, path := range []string{"/app/simulate", "/store/bank/key", "custom/x", "/cosmos.tx.v1beta1.Service/Unknown", "/cosmos.tx.v1beta1.Tx/Simulate", ""} {
		require.Nil(t, requestDescriptor(registry, path), path)
	}
}
