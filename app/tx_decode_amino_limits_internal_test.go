package app

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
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

func TestCheckTxDecodeAminoLimitsCountsEveryKindOfPrefix(t *testing.T) {
	leaf := []byte{0x08, 0x01}
	prefixes := map[string][]byte{
		"values with a type prefix":            {0xa1, 0xb2, 0xc3, 0xd4},
		"values with a disambiguated prefix":   {0x00, 0x01, 0x02, 0x03, 0xa1, 0xb2, 0xc3, 0xd4},
		"values with a prefix that is a field": {0x08, 0x01, 0x10, 0x01},
	}
	for name, prefix := range prefixes {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, checkTxDecodeAminoLimits(nestAminoValue(leaf, maxAminoNestingDepth, prefix)))
			err := checkTxDecodeAminoLimits(nestAminoValue(leaf, maxAminoNestingDepth+1, prefix))
			require.ErrorContains(t, err, "amino nesting depth exceeds")
		})
	}
	// A value with no type prefix between two values with a prefix, as
	// StdSignature is between StdTx and a public key, does not hide the
	// values inside it. Its length takes one, two or three bytes.
	for _, padding := range []int{0, 200, 20000} {
		t.Run(fmt.Sprintf("values with no type prefix and %d more bytes", padding), func(t *testing.T) {
			pad := protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), make([]byte, padding))
			nest := func(levels int) []byte {
				value := leaf
				for range levels {
					value = nestAminoValue(value, 1, prefixes["values with a type prefix"])
					value = append(nestAminoValue(value, 1, nil), pad...)
				}
				return nestAminoValue(value, 1, prefixes["values with a type prefix"])
			}
			// The bytes do not say if a value has a type prefix, so a
			// value with no prefix can count as one level.
			require.NoError(t, checkTxDecodeAminoLimits(nest(maxAminoNestingDepth/2-1)))
			require.ErrorContains(t, checkTxDecodeAminoLimits(nest(maxAminoNestingDepth)), "amino nesting depth exceeds")
		})
	}
	t.Run("values with no type prefix do not add depth", func(t *testing.T) {
		value := nestAminoValue(leaf, maxAminoNestingDepth, nil)
		require.NoError(t, checkTxDecodeAminoLimits(nestAminoValue(value, 1, prefixes["values with a type prefix"])))
	})
	t.Run("values with no type prefix nested without end", func(t *testing.T) {
		value := nestAminoValue(leaf, 10_000, nil)
		require.Error(t, checkTxDecodeAminoLimits(value))
	})
	t.Run("only Msgs and Signatures of StdTx are read", func(t *testing.T) {
		deep := nestAminoValue(leaf, 2*maxAminoNestingDepth, prefixes["values with a type prefix"])
		for num := protowire.Number(1); num <= 6; num++ {
			tx := protowire.AppendBytes(protowire.AppendTag(bytes.Clone(prefixes["values with a type prefix"]), num, protowire.BytesType), deep)
			err := checkTxDecodeAminoLimits(tx)
			if num == stdTxMsgsField || num == stdTxSignaturesField {
				require.ErrorContains(t, err, "amino nesting depth exceeds", "field %d", num)
			} else {
				require.NoError(t, err, "field %d", num)
			}
		}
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
