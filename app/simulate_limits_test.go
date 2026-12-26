package app

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestExceedsDepth(t *testing.T) {
	nest := func(levels int) []byte {
		bz := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
		for range levels {
			bz = protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), bz)
		}
		return bz
	}
	require.False(t, exceedsDepth(nil, 0))
	require.False(t, exceedsDepth(nest(maxSimulateTxDepth), maxSimulateTxDepth))
	require.True(t, exceedsDepth(nest(maxSimulateTxDepth+1), maxSimulateTxDepth))

	t.Run("fields before the nested one", func(t *testing.T) {
		prefix := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1<<40)
		prefix = protowire.AppendFixed64(protowire.AppendTag(prefix, 3, protowire.Fixed64Type), 1)
		prefix = protowire.AppendFixed32(protowire.AppendTag(prefix, 4, protowire.Fixed32Type), 1)
		prefix = protowire.AppendTag(prefix, 5, protowire.StartGroupType)
		prefix = protowire.AppendTag(prefix, 5, protowire.EndGroupType)
		require.True(t, exceedsDepth(append(prefix, nest(maxSimulateTxDepth+1)...), maxSimulateTxDepth))
	})
	t.Run("a tag with more bits than a field number", func(t *testing.T) {
		// Generated decoders cut the field number of this tag to 2.
		bz := nest(maxSimulateTxDepth)
		tag := protowire.AppendVarint(nil, 1<<35|2<<3|uint64(protowire.BytesType))
		require.True(t, exceedsDepth(protowire.AppendBytes(tag, bz), maxSimulateTxDepth))
	})
	t.Run("bytes that are not a message", func(t *testing.T) {
		r := rand.New(rand.NewSource(1))
		random := make([]byte, 1<<20)
		for range 20 {
			_, _ = r.Read(random)
			require.False(t, exceedsDepth(random, maxSimulateTxDepth))
		}
		for b := range 256 {
			for i := range random {
				random[i] = byte(b)
			}
			require.False(t, exceedsDepth(random, maxSimulateTxDepth), b)
		}
	})
}
