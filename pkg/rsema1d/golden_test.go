package rsema1d_test

import (
	"crypto/sha256"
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
// arguments.
func goldenRows(k, rowSize int) [][]byte {
	rows := make([][]byte, k)
	for i := range rows {
		rows[i] = make([]byte, rowSize)
		for j := range rows[i] {
			rows[i][j] = byte(i*31 + j*7 + k)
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
		{4, 4, 64, "cc20da1f3d01301545889b517912901d224d0920db898d1a389c5b77e1e23e90", "d99287338cc0b4da58b78ad814f259c23ca645663c7de971cc755d4870ed28c8"},
		{8, 24, 512, "a5700ae516b7262e4b0fcc18ac900bff1298d85e5744ca3344334b04f0417e9e", "8388f2447921965df77d555a244656a1968ff3a9451089b2beac8c6058d4bd99"},
		{16, 16, 4096, "8e274be78ca9625a082b42ec58578dd3af9bddc444f4c0840b6323efc5595771", "b99ca2b9f5c431793a519eb77ec02bd393c20033b234be1f9816d7af0f4079cd"},
		{64, 192, 8192, "9922e96846271109cba2c91d2a47a4de3558edc521cada00d562d0d451b0d247", "e944b392283787e0cdbef30041715148f6b714741b377cb102652f4d757adb02"},
		{256, 256, 1024, "ba642edc545fc62ab16d9a7ce1f7fef135a8072f7dd30d0a8e7ac7ebc2852e04", "def2577202433fc80266d697d79197bea7302fdb1cec7e799c5eebf1ac2c3355"},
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
		"2aab67fdd9e3c8c576fab07ddee694892aabca6d7b371c55e6773d6e4e764d505858c24f7216120f026d65567a71bdb0adadc9df17c4c09f92828a4deae1f5f8",
		"d063383564657843c2323eb55c2ea48f1eada2a538ffe2d352f1fdefccbeb398535eef49ce373a2e2eebe4d0f7f79591818c6ed926c2cfbebea3ac9f67677a7e",
		"e3fe39a499bb0899b22f5db43f33d4556e73a1343962d109222f5dc5afa300818d80649b0d5459494d35351226297676626f500bad1c11d9ddc0c0aab6b9a4a4",
		"1d367a6c18bd3c9f82e7df7cb1fb60d3def5f5fc66aa2b0f12291184216bfa490206d51dcd75756865333814272f5a574a4e0b8d009a9af8f5e1ea38b7bfafa2",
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
