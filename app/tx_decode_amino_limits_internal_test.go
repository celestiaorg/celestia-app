package app

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

// nestAminoValue returns value wrapped in levels length-delimited fields.
// Each level starts with prefix, which stands for an amino type prefix.
func nestAminoValue(value []byte, levels int, prefix []byte) []byte {
	for range levels {
		value = protowire.AppendBytes(protowire.AppendTag(bytes.Clone(prefix), 1, protowire.BytesType), value)
	}
	return value
}

func TestCheckTxDecodeAminoLimitsCountsEveryKindOfNesting(t *testing.T) {
	leaf := []byte{0x08, 0x01}
	prefixes := map[string][]byte{
		"values with no type prefix":           nil,
		"values with a type prefix":            {0xa1, 0xb2, 0xc3, 0xd4},
		"values with a disambiguated prefix":   {0x00, 0x01, 0x02, 0x03, 0xa1, 0xb2, 0xc3, 0xd4},
		"values with a prefix that is a field": {0x08, 0x01, 0x10, 0x01},
	}
	for name, prefix := range prefixes {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, checkTxDecodeAminoLimits(nestAminoValue(leaf, maxAminoNestingDepth-2, prefix)))
			err := checkTxDecodeAminoLimits(nestAminoValue(leaf, maxAminoNestingDepth+1, prefix))
			require.ErrorContains(t, err, "amino nesting depth exceeds")
		})
	}
	t.Run("a mix of values with and without a type prefix", func(t *testing.T) {
		value := leaf
		for i := range 2 * maxAminoNestingDepth {
			var prefix []byte
			if i%3 == 0 {
				prefix = prefixes["values with a type prefix"]
			}
			value = nestAminoValue(value, 1, prefix)
		}
		require.ErrorContains(t, checkTxDecodeAminoLimits(value), "amino nesting depth exceeds")
	})
	t.Run("empty and invalid bytes", func(t *testing.T) {
		for _, bz := range [][]byte{nil, {}, {0x00}, {0x0a}, {0x0a, 0x05, 0x01}, {0x0b, 0x0c}, bytes.Repeat([]byte{0xff}, 64)} {
			require.NoError(t, checkTxDecodeAminoLimits(bz))
		}
	})
}

// TestCheckTxDecodeAminoLimitsBoundsItsWork checks that the nesting depth
// check stops early on bytes that make it read the same fields many times.
func TestCheckTxDecodeAminoLimitsBoundsItsWork(t *testing.T) {
	// Each level is one field with a 4-byte header, so the level is read
	// two times: as a nested value, and as fields after a 4-byte prefix.
	// The innermost fields are then read 2^levels times.
	const levels = maxAminoNestingDepth - 2
	value := bytes.Repeat([]byte{0x08, 0x01}, 1<<19)
	for range levels {
		length := uint64(len(value))
		require.Less(t, length, uint64(1<<21))
		value = slices.Concat([]byte{0x0a, byte(length) | 0x80, byte(length>>7) | 0x80, byte(length >> 14)}, value)
	}
	require.LessOrEqual(t, len(value), appconsts.MaxTxSize)

	start := time.Now()
	err := checkTxDecodeAminoLimits(value)
	elapsed := time.Since(start)
	require.ErrorContains(t, err, "too many fields")
	require.Less(t, elapsed, 5*time.Second)
	t.Logf("checked %d bytes in %s", len(value), elapsed)
}

func TestCheckTxEncodeAminoLimits(t *testing.T) {
	open := strings.Repeat(`{"a":[`, maxAminoJSONNestingDepth/2)
	require.NoError(t, checkTxEncodeAminoLimits(open))
	require.NoError(t, checkTxEncodeAminoLimits(""))
	require.ErrorContains(t, checkTxEncodeAminoLimits(open+"["), "amino JSON nesting depth exceeds")
	require.ErrorContains(t, checkTxEncodeAminoLimits(strings.Repeat("[]", 10)+open+"{"), "amino JSON nesting depth exceeds")

	// Brackets inside strings do not nest.
	inString := `{"memo":"` + strings.Repeat(`[{\"\\`, 10*maxAminoJSONNestingDepth) + `"}`
	require.NoError(t, checkTxEncodeAminoLimits(inString))
	// A string that ends with an escaped backslash does not hide the
	// brackets after it.
	require.ErrorContains(t, checkTxEncodeAminoLimits(`{"memo":"\\",`+open+"["), "amino JSON nesting depth exceeds")
}
