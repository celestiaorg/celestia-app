package rsema1d_test

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d"
	"github.com/klauspost/reedsolomon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file pin the exact output of rsema1d and of the
// github.com/klauspost/reedsolomon Leopard GF(2^16) codec that it calls.
// rsema1d also reads parity bytes with the Leopard chunk layout (see
// field.GF16FromLeopard), so a dependency bump that changes the parity bytes
// or their layout changes every commitment.
//
// The expected values were computed once with klauspost/reedsolomon v1.14.2.
// Do not update them to make a dependency bump pass: a changed value means
// that commitments made by old and new nodes or clients no longer match.

// specVectorRows returns k rows of rowSize bytes. Each row is all zeros except
// the last byte, which is the row index plus one. This is the input of the
// test vectors in SPEC.md section 6 and of cmd/testvectors.
func specVectorRows(k, rowSize int) [][]byte {
	rows := make([][]byte, k)
	for i := range rows {
		rows[i] = make([]byte, rowSize)
		rows[i][rowSize-1] = byte(i + 1)
	}
	return rows
}

// goldenRows returns k rows of rowSize bytes. The content depends only on the
// arguments. Each 32-byte block is SHA-256(k, rowSize, row, block), so no two
// blocks, Leopard chunks or column ranges repeat. A test with repeating input
// would not see a bug that reads or writes the wrong part of a row.
func goldenRows(k, rowSize int) [][]byte {
	rows := make([][]byte, k)
	var counter [32]byte
	for i := range rows {
		rows[i] = make([]byte, rowSize)
		for block := 0; block*sha256.Size < rowSize; block++ {
			binary.BigEndian.PutUint64(counter[0:], uint64(k))
			binary.BigEndian.PutUint64(counter[8:], uint64(rowSize))
			binary.BigEndian.PutUint64(counter[16:], uint64(i))
			binary.BigEndian.PutUint64(counter[24:], uint64(block))
			sum := sha256.Sum256(counter[:])
			copy(rows[i][block*sha256.Size:], sum[:])
		}
	}
	return rows
}

// cpuOptions lists encoder options that select each code path of
// klauspost/reedsolomon. Every code path must give the same bytes, or nodes on
// different CPUs compute different commitments. Options for SIMD features that
// the CPU does not have change nothing, so all cases pass on every machine.
var cpuOptions = []struct {
	name string
	opts []reedsolomon.Option
}{
	{"default", nil},
	{"no GFNI", []reedsolomon.Option{reedsolomon.WithGFNI(false), reedsolomon.WithAVXGFNI(false)}},
	{"no AVX512", []reedsolomon.Option{reedsolomon.WithAVX512(false), reedsolomon.WithGFNI(false), reedsolomon.WithAVXGFNI(false)}},
	{"SSSE3 only", []reedsolomon.Option{reedsolomon.WithAVX512(false), reedsolomon.WithGFNI(false), reedsolomon.WithAVXGFNI(false), reedsolomon.WithAVX2(false)}},
	{"generic", []reedsolomon.Option{
		reedsolomon.WithAVX512(false), reedsolomon.WithGFNI(false), reedsolomon.WithAVXGFNI(false),
		reedsolomon.WithAVX2(false), reedsolomon.WithSSSE3(false), reedsolomon.WithSSE2(false),
		reedsolomon.WithNEON(false), reedsolomon.WithSVE(false),
	}},
}

func goldenCommitment(t *testing.T, cfg *rsema1d.Config, data [][]byte, opts ...reedsolomon.Option) (rsema1d.Commitment, [][]byte) {
	t.Helper()
	coder, err := rsema1d.NewCoder(cfg, opts...)
	require.NoError(t, err)
	rowSize := len(data[0])
	rows := make([][]byte, cfg.K+cfg.N)
	for i := range rows {
		rows[i] = make([]byte, rowSize)
		if i < cfg.K {
			copy(rows[i], data[i])
		}
	}
	ed, err := coder.Encode(rows)
	require.NoError(t, err)
	return ed.Commitment(), rows
}

func hashRows(rows [][]byte) string {
	h := sha256.New()
	for _, r := range rows {
		h.Write(r)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TestSpecTestVectors checks the commitments that SPEC.md section 6 documents.
// Other implementations of rsema1d use these vectors, so they must not change.
func TestSpecTestVectors(t *testing.T) {
	testCases := []struct {
		name          string
		k, n, rowSize int
		want          string
	}{
		{"6.1 K=4 N=4 rowSize=64", 4, 4, 64, "f57fdff87d54f71bc0c860808b046356c8d4850e67b923e08411208df08cb5ab"},
		{"6.2 K=4 N=12 rowSize=256", 4, 12, 256, "8ac46440862f280346635eee5075f81ff04b659fb7a86c1e25a28f5f71c3f97e"},
	}
	for _, tc := range testCases {
		for _, workers := range []int{1, 4} {
			for _, cpu := range cpuOptions {
				t.Run(fmt.Sprintf("%s/%d workers/%s", tc.name, workers, cpu.name), func(t *testing.T) {
					cfg := &rsema1d.Config{K: tc.k, N: tc.n, WorkerCount: workers}
					got, _ := goldenCommitment(t, cfg, specVectorRows(tc.k, tc.rowSize), cpu.opts...)
					assert.Equal(t, tc.want, hex.EncodeToString(got[:]))
				})
			}
		}
	}
}

// TestCoderGoldenOutputs pins the parity rows and the commitment for inputs
// that are larger than the SPEC.md vectors. The larger row sizes make
// Coder.Encode split each row into column ranges that it encodes in parallel,
// so the cases also check that the split gives the same bytes as one encode.
func TestCoderGoldenOutputs(t *testing.T) {
	testCases := []struct {
		k, n, rowSize int
		wantParity    string
		wantCommit    string
	}{
		{4, 4, 64, "426fb128372b50a8b0ca4aa31883bfaa552deeaf0dbba2433ee7db4c6779339b", "d0bd06e498992f4fe99a3c9ab23669d29dbdb4cbd1a6c584ed1b4a2a0a33eddf"},
		{8, 24, 512, "cbcfa07d555d57e272a2bb3683a6f52cd5f30d504ceb20057279baab02b56c4c", "55d277a4ed6cff74af06003e9d95f40befb56aa5c966776798e7e3fae402d9b4"},
		{16, 16, 4096, "969da1c9fc85ac8c7434711efbd6a3dda1ca1d34212d319f1222032ac078b260", "76e843ee12210a1e611cebef393a29203d03f78db54c82afcbb2cee1bc902efd"},
		{64, 192, 8192, "78ac97bf07779ddbafe21f6030a37562659fa801dd5b01c5105f9b9977e8a3df", "2ffca3e4a1c03484020d55f2e40d0919fbda4298dd5a76701e3fd65e4950b22b"},
		{256, 256, 1024, "7bf587ccc59257ee6101373326b42efe005960ffcd1844674c47e93080833a19", "c768d36369528980fd7c1510bb22d56dcc79e036571d5a5c9bde04e04bdf8931"},
	}
	for _, tc := range testCases {
		for _, workers := range []int{1, 4} {
			for _, cpu := range cpuOptions {
				name := fmt.Sprintf("K=%d N=%d rowSize=%d/%d workers/%s", tc.k, tc.n, tc.rowSize, workers, cpu.name)
				t.Run(name, func(t *testing.T) {
					cfg := &rsema1d.Config{K: tc.k, N: tc.n, WorkerCount: workers}
					commitment, rows := goldenCommitment(t, cfg, goldenRows(tc.k, tc.rowSize), cpu.opts...)
					assert.Equal(t, tc.wantParity, hashRows(rows[tc.k:]), "parity rows")
					assert.Equal(t, tc.wantCommit, hex.EncodeToString(commitment[:]), "commitment")
				})
			}
		}
	}
}

// TestLeopardGF16GoldenParityBytes pins every parity byte of a small encode
// done directly with klauspost/reedsolomon, the same way NewCoder and
// NewVerifier build their encoders. A failure shows which bytes changed.
func TestLeopardGF16GoldenParityBytes(t *testing.T) {
	want := []string{
		"0f9e89afa0530c4682ef3a0c3dd75f2db8f034de5acfb25ed85e41a018cec7311cf645d5a21fd06b5cded28571bb5d45c9846c77c5c806f8b07f24aa0d5f98ec",
		"2a0a6a6afd27a32d5e2380621a21d7f4d66fd0da2ce9beb80a4975302cb6470ffc34747a2b026a30825a699acaedc6160b13b5b157eecc4273c60dc583caf4ed",
		"4c6e2d670e5b2ccb0cf68c333996418aca993d86c94a5d0d85d71406f8e6481cd8e08b2ed04a000d01c1f760c8d90c8768a52575393d7829d6709b012e507412",
		"af98f3ccd412445bcabdb4b7d1ec8aae51861a7215b6bd551b579d071b3c59a57f9f288f023c1b73cb8266c8832582064db8cb297ff2c496a0004825601c5bcb",
	}
	for _, cpu := range cpuOptions {
		t.Run(cpu.name, func(t *testing.T) {
			opts := append([]reedsolomon.Option{reedsolomon.WithLeopardGF16(true)}, cpu.opts...)
			enc, err := reedsolomon.New(4, 4, opts...)
			require.NoError(t, err)
			shards := append(goldenRows(4, 64), make([][]byte, 4)...)
			for i := 4; i < 8; i++ {
				shards[i] = make([]byte, 64)
			}
			require.NoError(t, enc.Encode(shards))
			got := make([]string, 4)
			for i, p := range shards[4:] {
				got[i] = hex.EncodeToString(p)
			}
			assert.Equal(t, want, got)

			// Reconstruct from exactly K shards, half of them parity.
			partial := make([][]byte, len(shards))
			for _, i := range []int{1, 3, 4, 6} {
				partial[i] = append([]byte(nil), shards[i]...)
			}
			require.NoError(t, enc.Reconstruct(partial))
			assert.Equal(t, shards, partial)
		})
	}
}

// TestLeopardGF16RejectsInvalidInput pins the errors that rsema1d relies on.
func TestLeopardGF16RejectsInvalidInput(t *testing.T) {
	enc, err := reedsolomon.New(4, 4, reedsolomon.WithLeopardGF16(true))
	require.NoError(t, err)

	t.Run("too few shards to reconstruct", func(t *testing.T) {
		shards := append(goldenRows(4, 64), make([][]byte, 4)...)
		for i := 4; i < 8; i++ {
			shards[i] = make([]byte, 64)
		}
		require.NoError(t, enc.Encode(shards))
		shards[0], shards[1], shards[2], shards[3], shards[4] = nil, nil, nil, nil, nil
		assert.ErrorIs(t, enc.Reconstruct(shards), reedsolomon.ErrTooFewShards)
	})
	t.Run("shard size not a multiple of 64", func(t *testing.T) {
		shards := make([][]byte, 8)
		for i := range shards {
			shards[i] = make([]byte, 65)
		}
		assert.ErrorIs(t, enc.Encode(shards), reedsolomon.ErrInvalidShardSize)
	})
	t.Run("shards of different sizes", func(t *testing.T) {
		shards := make([][]byte, 8)
		for i := range shards {
			shards[i] = make([]byte, 64)
		}
		shards[2] = make([]byte, 128)
		assert.ErrorIs(t, enc.Encode(shards), reedsolomon.ErrShardSize)
	})
	t.Run("total shards above 65536", func(t *testing.T) {
		_, err := reedsolomon.New(32768, 32769, reedsolomon.WithLeopardGF16(true))
		assert.ErrorIs(t, err, reedsolomon.ErrMaxShardNum)
	})
}
