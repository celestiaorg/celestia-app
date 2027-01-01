package fibre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"math/rand/v2"
	"runtime"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre/validator"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/field"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/merkle"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/rlc"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	cmted25519 "github.com/cometbft/cometbft/crypto/ed25519"
	core "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
)

const (
	testK       = 8
	testN       = 8
	testRowSize = 256
)

// newTestDownload returns a download primed for one encoded data set, plus
// the matching row proofs and RLC. Validators are synthesized with the given
// per-validator ExpectedRows.
func newTestDownload(t *testing.T, expected ...int) (*download, []*rsema1d.RowProof, rlc.Vector) {
	t.Helper()
	cfg := &rsema1d.Config{K: testK, N: testN, WorkerCount: 1}
	coder, err := rsema1d.NewCoder(cfg)
	require.NoError(t, err)

	// Write a valid blob header at the start of data[0] so the post-Reconstruct
	// decode in download.Blob succeeds; the remaining bytes are random.
	data := make([][]byte, testK)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = make([]byte, testRowSize)
		for j := range data[i] {
			data[i][j] = byte(r.IntN(256))
		}
	}
	hdr := newBlobHeaderV0(testK*testRowSize - blobHeaderLen)
	hdr.marshalTo(data[0])
	rows := make([][]byte, cfg.K+cfg.N)
	copy(rows, data)
	for i := cfg.K; i < cfg.K+cfg.N; i++ {
		rows[i] = make([]byte, testRowSize)
	}
	ed, err := coder.Encode(rows)
	require.NoError(t, err)
	commitment, rlc := ed.Commitment(), ed.RLC()

	proofs := make([]*rsema1d.RowProof, testK+testN)
	for i := range proofs {
		p, err := ed.GenerateRowProof(i)
		require.NoError(t, err)
		proofs[i] = p
	}

	selected := make([]validator.SelectedValidator, len(expected))
	for i, n := range expected {
		priv := cmted25519.GenPrivKey()
		selected[i] = validator.SelectedValidator{
			Validator:    &core.Validator{Address: priv.PubKey().Address(), PubKey: priv.PubKey(), VotingPower: 1},
			ExpectedRows: n,
		}
	}

	blobCfg := BlobConfig{
		OriginalRows: testK,
		ParityRows:   testN,
		MaxDataSize:  testK*testRowSize - blobHeaderLen,
		Coder:        coder,
	}
	d, err := newDownload(blobCfg, NewBlobID(0, commitment), selected)
	require.NoError(t, err)
	t.Cleanup(d.freeSlab)
	return d, proofs, rlc
}

// TestParseShardRejectsOversizedRLCs checks that parseShard rejects a
// wrong-sized RLC field on byte length before decoding it, mirroring the
// server upload check. v0 requires exactly one GF128 value per original row.
func TestParseShardRejectsOversizedRLCs(t *testing.T) {
	shard := &types.BlobShard{
		Rows: []*types.BlobRow{{}},                  // one row so the earlier row checks pass
		Rlcs: make([]byte, 2*testK*field.GF128Size), // twice the expected size, still 16-byte aligned
	}

	_, _, err := parseShard(shard, testK)
	require.Error(t, err)
	require.Contains(t, err.Error(), "RLC bytes, got")
}

// A malicious/custom uploader can serve a shard whose row size exceeds the
// reader's configured MaxRowSize. AddShard must reject it gracefully rather
// than allocating a slab for it.
func TestDownload_OversizedRowReturnsError(t *testing.T) {
	cfg := &rsema1d.Config{K: testK, N: testN, WorkerCount: 1}
	coder, err := rsema1d.NewCoder(cfg)
	require.NoError(t, err)

	data := make([][]byte, testK)
	r := rand.New(rand.NewPCG(1, 2))
	for i := range data {
		data[i] = make([]byte, testRowSize)
		for j := range data[i] {
			data[i][j] = byte(r.IntN(256))
		}
	}
	hdr := newBlobHeaderV0(testK*testRowSize - blobHeaderLen)
	hdr.marshalTo(data[0])
	rows := make([][]byte, cfg.K+cfg.N)
	copy(rows, data)
	for i := cfg.K; i < cfg.K+cfg.N; i++ {
		rows[i] = make([]byte, testRowSize)
	}
	ed, err := coder.Encode(rows)
	require.NoError(t, err)
	commitment, rlcVec := ed.Commitment(), ed.RLC()

	proofs := make([]*rsema1d.RowProof, testK)
	for i := range proofs {
		p, err := ed.GenerateRowProof(i)
		require.NoError(t, err)
		proofs[i] = p
	}

	priv := cmted25519.GenPrivKey()
	selected := []validator.SelectedValidator{{
		Validator:    &core.Validator{Address: priv.PubKey().Address(), PubKey: priv.PubKey(), VotingPower: 1},
		ExpectedRows: testK,
	}}

	// Reader is configured for a MaxRowSize smaller than the wire row size, as
	// if the attacker's row exceeds the protocol maximum the reader pool backs.
	const readerMaxRowSize = testRowSize / 2
	blobCfg := BlobConfig{
		OriginalRows: testK,
		ParityRows:   testN,
		MaxDataSize:  testK*testRowSize - blobHeaderLen,
		MaxRowSize:   readerMaxRowSize,
		Coder:        coder,
	}
	d, err := newDownload(blobCfg, NewBlobID(0, commitment), selected)
	require.NoError(t, err)
	t.Cleanup(d.freeSlab)

	from, ok := d.pick()
	require.True(t, ok)
	_, err = d.AddShard(from, proofs, rlcVec, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "row size")
}

// First validator's reservation overshoots K; the K-budget gate prevents
// dispatching the second.
func TestDownload_OverReservationGatesFurtherDispatch(t *testing.T) {
	d, proofs, rlc := newTestDownload(t, testK+5, testK/2)
	for from := range d.ShardSources(context.Background()) {
		_, err := d.AddShard(from, proofs[:testK], rlc, nil)
		require.NoError(t, err)
	}
	blob, err := d.Blob(context.Background())
	require.NoError(t, err)
	require.NotNil(t, blob)
	require.Equal(t, testK, d.RowsCount())
}

// Both validators deliver the same row indices; dedup keeps rowsHave counting
// unique rows.
func TestDownload_DuplicateRowsDoNotDoubleCount(t *testing.T) {
	d, proofs, rlc := newTestDownload(t, testK/2, testK/2)
	for from := range d.ShardSources(context.Background()) {
		_, err := d.AddShard(from, proofs[:testK/2], rlc, nil)
		require.NoError(t, err)
	}
	_, err := d.Blob(context.Background())
	require.ErrorIs(t, err, ErrNotEnoughShards)
	require.Equal(t, testK/2, d.RowsCount())
}

// ShardSources must dispatch only as many workers as the K-row budget needs,
// and exactly that many more when early workers fail — never the whole set.
// Workers run concurrently (goroutine per yield, as Client.downloadBlob does),
// so this exercises the pick gate (Want() <= inflight) with multiple in-flight
// reservations: the burst fills the budget, parks, and only re-dispatches as
// completing/skipping workers free capacity.
func TestDownload_DispatchCount(t *testing.T) {
	const chunk = 2              // ExpectedRows each validator reserves and delivers
	const needed = testK / chunk // workers required to cover K (=4)

	for _, tc := range []struct {
		name     string
		failures int
		want     int
	}{
		{"minimal_on_happy_path", 0, needed},
		{"escalates_by_failure_count", 3, needed + 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expected := make([]int, testK) // more validators available than needed
			for i := range expected {
				expected[i] = chunk
			}
			d, proofs, rlc := newTestDownload(t, expected...)

			yields, delivered := 0, 0
			for from := range d.ShardSources(context.Background()) {
				yields++
				if yields <= tc.failures {
					d.SkipShard(from) // worker failed: release without rows
					continue
				}
				shard := proofs[delivered*chunk : delivered*chunk+chunk]
				delivered++
				go func() { _, _ = d.AddShard(from, shard, rlc, nil) }()
			}
			// ShardSources returns only once inflight==0 — every dispatched
			// worker has stored and released — so Blob is safe to read s.rows
			// without a WaitGroup. A failed AddShard surfaces as missing rows
			// (ErrNotEnoughShards from Blob), not a silent pass.
			require.Equal(t, tc.want, yields, "dispatched worker count")

			blob, err := d.Blob(context.Background())
			require.NoError(t, err)
			require.NotNil(t, blob)
		})
	}
}

// A validator certifies a blob whose row tree commits a garbage original row
// while the RLC vector and parity come from the honest rows. The row passes its
// Merkle proof and is stored; Blob reports it once, the shard loop re-enters,
// and the blob is recovered from another validator's parity rows.
func TestDownload_RecoversFromPoisonedOriginalRow(t *testing.T) {
	const bad = 3
	// validator 0 holds honest originals and fixes the row size; validator 1 holds
	// the rest, including the poisoned one, which is only checked by Blob;
	// validator 2 holds parity
	d, shards, vec, want := poisonedDownload(t, []int{bad}, [][]int{
		rowRange(testK/2, testK),
		rowRange(0, testK/2),
		rowRange(testK, testK+testN),
	})

	ctx := context.Background()
	dispatched, refetches, released := 0, 0, 0
	var blob *Blob
	var err error
	for {
		for from := range d.ShardSources(ctx) {
			d.retain(func() { released++ })
			_, err := d.AddShard(from, shards[dispatched], vec, nil)
			require.NoError(t, err)
			dispatched++
		}
		blob, err = d.Blob(ctx)
		if errors.Is(err, errRefetch) {
			// retained shard buffers must survive until the final Blob
			require.Zero(t, released)
			refetches++
			continue
		}
		break
	}
	require.NoError(t, err)
	require.Equal(t, 1, refetches)
	require.Equal(t, 3, dispatched)
	require.Equal(t, dispatched, released)
	require.Equal(t, want, blob.Data())
}

// Invalid original rows can also arrive after the refetch. Their shard is
// rejected when it arrives, and the blob is recovered from the next validator.
func TestDownload_RecoversFromPoisonedRowAfterRefetch(t *testing.T) {
	d, shards, vec, want := poisonedDownload(t, []int{1, 2}, [][]int{
		rowRange(3, testK),
		{0, 1, testK},
		{2},
		rowRange(testK+1, testK+testN),
	})

	ctx := context.Background()
	dispatched, refetches := 0, 0
	var skipped []int
	var blob *Blob
	var err error
	for {
		for from := range d.ShardSources(ctx) {
			if _, err := d.AddShard(from, shards[dispatched], vec, nil); err != nil {
				d.SkipShard(from)
				skipped = append(skipped, dispatched)
			}
			dispatched++
		}
		blob, err = d.Blob(ctx)
		if !errors.Is(err, errRefetch) {
			break
		}
		refetches++
	}
	require.NoError(t, err)
	require.Equal(t, 1, refetches)
	require.Equal(t, []int{2}, skipped)
	require.Equal(t, 4, dispatched)
	require.Equal(t, want, blob.Data())
}

func rowRange(from, to int) []int {
	out := make([]int, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, i)
	}
	return out
}

// poisonedDownload builds a download of a blob whose row tree commits garbage
// at the bad original rows, while the RLC vector and parity come from the honest
// rows. Validator i serves the rows of shards[i]. It returns the download, the
// shards, the RLC vector and the honest blob data.
func poisonedDownload(t *testing.T, bad []int, shards [][]int) (*download, [][]*rsema1d.RowProof, rlc.Vector, []byte) {
	t.Helper()
	cfg := &rsema1d.Config{K: testK, N: testN, WorkerCount: 1}
	coder, err := rsema1d.NewCoder(cfg)
	require.NoError(t, err)

	r := rand.New(rand.NewPCG(5, 6))
	rows := make([][]byte, testK+testN)
	for i := range rows {
		rows[i] = make([]byte, testRowSize)
		if i < testK {
			for j := range rows[i] {
				rows[i][j] = byte(r.IntN(256))
			}
		}
	}
	hdr := newBlobHeaderV0(testK*testRowSize - blobHeaderLen)
	hdr.marshalTo(rows[0])
	ed, err := coder.Encode(rows)
	require.NoError(t, err)

	honest := make([][]byte, testK+testN)
	for i := range honest {
		honest[i] = bytes.Clone(ed.Row(i))
	}
	committed := append([][]byte(nil), honest...)
	for _, idx := range bad {
		committed[idx] = bytes.Repeat([]byte{0xAB}, testRowSize)
	}

	tree := merkle.NewTree(nil, committed, 1)
	rowRoot := tree.Root()
	coeffs := rlc.DeriveCoefficients(rowRoot, testK, testN, testRowSize, 1)
	vec := rlc.Compute(honest[:testK], coeffs, 1)
	rlcLeaves := make([][]byte, testK)
	for i := range rlcLeaves {
		rlcLeaves[i] = make([]byte, field.GF128Size)
		field.EncodeGF128(rlcLeaves[i], vec[i])
	}
	rlcRoot := merkle.NewTree(nil, rlcLeaves, 1).Root()
	commitment := sha256.Sum256(append(rowRoot[:], rlcRoot[:]...))

	proofs := make([][]*rsema1d.RowProof, len(shards))
	selected := make([]validator.SelectedValidator, len(shards))
	for i, indices := range shards {
		for _, idx := range indices {
			proof, err := tree.Proof(idx)
			require.NoError(t, err)
			proofs[i] = append(proofs[i], &rsema1d.RowProof{Index: idx, Row: bytes.Clone(committed[idx]), RowProof: proof})
		}
		priv := cmted25519.GenPrivKey()
		selected[i] = validator.SelectedValidator{
			Validator:    &core.Validator{Address: priv.PubKey().Address(), PubKey: priv.PubKey(), VotingPower: 1},
			ExpectedRows: len(indices),
		}
	}
	blobCfg := BlobConfig{
		OriginalRows: testK,
		ParityRows:   testN,
		MaxDataSize:  testK*testRowSize - blobHeaderLen,
		Coder:        coder,
	}
	d, err := newDownload(blobCfg, NewBlobID(0, commitment), selected)
	require.NoError(t, err)
	t.Cleanup(d.freeSlab)
	return d, proofs, vec, bytes.Join(honest[:testK], nil)[blobHeaderLen:]
}

// TestAddShard_DoesNotRetainRejectedShard checks that a rejected shard's buffer
// does not stay retained for the whole download, while an accepted shard with
// parity rows stays retained until Blob.
func TestAddShard_DoesNotRetainRejectedShard(t *testing.T) {
	d, proofs, vec := newTestDownload(t, 1, 1)

	bad := *proofs[testK]
	bad.Index = testK + testN // out of range, but still counted as parity
	released := 0
	from, ok := d.pick()
	require.True(t, ok)
	retained, err := d.AddShard(from, []*rsema1d.RowProof{&bad}, vec, func() { released++ })
	require.Error(t, err)
	require.False(t, retained)
	require.Empty(t, d.releases)
	d.SkipShard(from)

	from, ok = d.pick()
	require.True(t, ok)
	retained, err = d.AddShard(from, []*rsema1d.RowProof{proofs[testK]}, vec, func() { released++ })
	require.NoError(t, err)
	require.True(t, retained)
	require.Zero(t, released)
}

// TestAddShard_RejectsRepeatedRows checks that a shard may hold each row once.
func TestAddShard_RejectsRepeatedRows(t *testing.T) {
	d, proofs, vec := newTestDownload(t, 2)
	from, ok := d.pick()
	require.True(t, ok)

	repeated := []*rsema1d.RowProof{proofs[testK], proofs[testK+1], proofs[testK]}
	retained, err := d.AddShard(from, repeated, vec, func() {})
	require.ErrorContains(t, err, "more than once")
	require.False(t, retained)
	require.Empty(t, d.releases)
	require.Zero(t, d.RowsCount())
	d.SkipShard(from)
}

// TestAddShard_RetainsBufferForNovelParityOnly checks that a shard buffer stays
// retained only if new parity rows make up at least half of the shard. A smaller
// number of new parity rows is copied, so the buffer is free for reuse.
func TestAddShard_RetainsBufferForNovelParityOnly(t *testing.T) {
	d, proofs, vec := newTestDownload(t, 1, 1, 1, 1)
	for _, tc := range []struct {
		name         string
		first, last  int
		wantRetained bool
	}{
		{"all parity rows are new", testK, testK + 4, true},
		{"no row is new", testK, testK + 4, false},
		{"one of four rows is new", testK + 1, testK + 5, false},
		{"original rows only", 0, 4, false},
	} {
		from, ok := d.pick()
		require.True(t, ok, tc.name)
		shard := make([]*rsema1d.RowProof, 0, tc.last-tc.first)
		for _, p := range proofs[tc.first:tc.last] {
			shard = append(shard, &rsema1d.RowProof{Index: p.Index, Row: bytes.Clone(p.Row), RowProof: p.RowProof})
		}
		buffers := make([][]byte, len(shard))
		for i, p := range shard {
			buffers[i] = p.Row
		}

		retained, err := d.AddShard(from, shard, vec, func() {})
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.wantRetained, retained, tc.name)
		if !retained {
			for _, buffer := range buffers { // the codec pool reuses the buffer
				clear(buffer)
			}
		}
	}
	require.Len(t, d.releases, 1)

	blob, err := d.Blob(context.Background())
	require.NoError(t, err)
	blob.Free()
	for i := testK; i < testK+5; i++ {
		require.Equal(t, proofs[i].Row, d.rows[i], "row %d", i)
	}
}

// newParityOnlyDownload returns a download with a single reconstruct slot that
// holds parity rows only, so the original rows must be reconstructed.
func newParityOnlyDownload(t *testing.T) *download {
	t.Helper()
	d, proofs, rlc := newTestDownload(t, testK)
	d.cfg.reconstructSlots = make(chan struct{}, 1)
	for from := range d.ShardSources(context.Background()) {
		_, err := d.AddShard(from, proofs[testK:], rlc, nil)
		require.NoError(t, err)
	}
	return d
}

// TestDownload_ReconstructWaitsForSlot checks that reconstruction takes one of
// the config's reconstruct slots, so at most cap(slots) work slabs are held at
// once, and that a download waiting for a slot gives up with its context.
func TestDownload_ReconstructWaitsForSlot(t *testing.T) {
	d := newParityOnlyDownload(t)
	d.cfg.reconstructSlots <- struct{}{} // another download holds the only slot
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := d.Blob(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, d.cfg.reconstructSlots, 1, "a waiting download must not take or release a slot")
}

func TestDownload_ReconstructReleasesSlot(t *testing.T) {
	d := newParityOnlyDownload(t)
	blob, err := d.Blob(context.Background())
	require.NoError(t, err)
	defer blob.Free()
	require.Empty(t, d.cfg.reconstructSlots)
}

func TestMaxConcurrentReconstructs(t *testing.T) {
	// Clear the variable first so a value exported in the developer's shell
	// cannot leak into the default checks.
	t.Setenv("FIBRE_MAX_CONCURRENT_RECONSTRUCTS", "")
	def := maxConcurrentReconstructs()
	require.Equal(t, max(2, runtime.GOMAXPROCS(0)/2), def)
	for _, bad := range []string{"0", "-1", "abc"} {
		t.Setenv("FIBRE_MAX_CONCURRENT_RECONSTRUCTS", bad)
		require.Equal(t, def, maxConcurrentReconstructs(), "invalid value %q must fall back to the default", bad)
	}
	t.Setenv("FIBRE_MAX_CONCURRENT_RECONSTRUCTS", "3")
	require.Equal(t, 3, maxConcurrentReconstructs())
}
