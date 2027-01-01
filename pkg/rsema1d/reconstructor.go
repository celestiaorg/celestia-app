package rsema1d

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/rlc"
)

// ErrNotEnoughRows is returned when reconstruction is attempted before K
// unique rows have been added to a Reconstructor.
var ErrNotEnoughRows = errors.New("not enough rows to reconstruct")

// ErrInvalidEncoding is returned when committed original rows do not match the
// committed RLC values.
var ErrInvalidEncoding = errors.New("original rows do not match committed RLC values")

// InvalidRowsError lists the original rows whose committed bytes do not match
// their committed RLC values. It wraps [ErrInvalidEncoding]. The listed rows
// can be dropped with [Reconstructor.Reject] and recovered from parity.
type InvalidRowsError struct {
	Indices []int
}

func (e *InvalidRowsError) Error() string {
	return fmt.Sprintf("%v: rows %v", ErrInvalidEncoding, e.Indices)
}

func (e *InvalidRowsError) Unwrap() error { return ErrInvalidEncoding }

// Reconstructor is the download-path row collector: it collects verified row
// proofs from many sources and recovers the K original rows once enough unique
// indices have arrived. Every row's Merkle proof is checked against the
// commitment as it lands, and parity rows are RLC-checked too. Original rows
// are RLC-checked once, in one batch, by [Reconstructor.Reconstruct]: a source
// cannot change them without breaking their proofs, so a mismatch there means
// the committed row itself is wrong. Reconstruct then reports every such row in
// an [InvalidRowsError]; the caller drops them with [Reconstructor.Reject] and
// fetches more rows, recovering the dropped ones from parity. From then on Add
// RLC-checks original rows too, so Reconstruct reports invalid rows at most once.
//
// Reconstructor does not own row storage. The caller supplies a row buffer to
// [Reconstructor.Reconstruct]; dedup happens internally via a per-index seen
// bitset.
//
// Concurrency:
//
//   - [Reconstructor.Add] is safe to call from many goroutines. The first
//     successful Add installs the cached RLC under verifierMu; subsequent Adds
//     take the lock-free fast path. Dedup and the
//     have-count update run under seenMu.
//   - Concurrent Add calls return disjoint Index sets, so callers may store
//     the returned novel proofs into their row buffer without further
//     synchronization.
//   - [Reconstructor.Reconstruct] must not race with Add. Drain in-flight Adds
//     before calling it.
type Reconstructor struct {
	coder *Coder

	commitment Commitment

	verifierMu  sync.Mutex
	verifierRLC atomic.Bool
	verifier    *Verifier

	// checked marks the original rows of the batch that installed the RLC:
	// that batch is fully RLC-checked, so Reconstruct skips them. Written once
	// under verifierMu, read by Reconstruct after Adds are drained.
	checked []bool

	// checkOriginals makes Add RLC-check original rows. Written by Reject while
	// no Add is in flight.
	checkOriginals bool

	seenMu   sync.Mutex
	seen     []bool
	rejected []bool // committed original rows that failed their RLC check
	have     int
}

// NewReconstructor builds a Reconstructor bound to this Coder's config and the
// target commitment.
func (c *Coder) NewReconstructor(commitment Commitment) (*Reconstructor, error) {
	verifier, err := NewVerifier(c.config)
	if err != nil {
		return nil, err
	}
	return &Reconstructor{
		coder:      c,
		commitment: commitment,
		verifier:   verifier,
		checked:    make([]bool, c.config.K),
		seen:       make([]bool, c.config.K+c.config.N),
		rejected:   make([]bool, c.config.K),
	}, nil
}

// Add verifies a batch of row proofs against the commitment using the given
// RLC, marks newly-unique indices as seen, and returns the novel proofs (those
// whose Index had not been seen before).
//
// Add checks every row's Merkle proof and the parity rows' RLCs, but defers the
// original rows' RLC checks to [Reconstructor.Reconstruct], which runs them once
// in a single batch. The first accepted batch is the exception: it fixes the
// row size every later batch must match, so all its rows are RLC-checked. After
// [Reconstructor.Reject] every batch is fully RLC-checked as well.
//
// Dedup compacts in place: the returned slice shares the input's backing
// array — Add overwrites proofs[0:n] with the novel ones, where n is the
// returned length. Any caller-held reference to the original slice is
// invalidated; iterate the returned slice exclusively.
//
// Safe to call concurrently. Concurrent Add calls return disjoint Index sets,
// so callers can store novel proofs into their own buffer without locking.
func (r *Reconstructor) Add(proofs []*RowProof, rlc rlc.Vector) ([]*RowProof, error) {
	if err := r.verify(rlc, proofs); err != nil {
		return nil, err
	}
	return r.addVerified(proofs), nil
}

func (r *Reconstructor) addVerified(proofs []*RowProof) []*RowProof {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	n := 0
	for _, p := range proofs {
		if r.seen[p.Index] { // rejected rows stay seen, so they are never re-added
			continue
		}
		r.seen[p.Index] = true
		proofs[n] = p
		n++
		r.have++
	}
	return proofs[:n]
}

// Reject drops original rows that failed their RLC check, as reported by an
// [InvalidRowsError] from [Reconstructor.Reconstruct], so they no longer count
// towards K and are never accepted again. Later Adds reject any batch that
// carries an invalid original row. The caller must also clear their slots in its
// row buffer before calling Reconstruct again. Caller must ensure no Add is in
// flight.
func (r *Reconstructor) Reject(indices []int) {
	r.checkOriginals = true
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	for _, idx := range indices {
		if idx < 0 || idx >= len(r.rejected) || r.rejected[idx] {
			continue
		}
		r.rejected[idx] = true
		if r.seen[idx] {
			r.have--
		}
		r.seen[idx] = true
	}
}

// Have returns the number of unique rows seen so far.
func (r *Reconstructor) Have() int {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	return r.have
}

// Want returns the number of additional unique rows needed before
// [Reconstructor.Reconstruct] can run. Returns 0 when ready.
func (r *Reconstructor) Want() int {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	if r.have >= r.coder.config.K {
		return 0
	}
	return r.coder.config.K - r.have
}

// Reconstruct fills any missing original rows in place via Reed-Solomon
// data-shard recovery. rows must have length K+N, with previously-Added rows
// placed at their reported indices and missing entries set to nil. Caller
// must ensure no Add is in flight.
//
// If committed original rows fail their RLC check, Reconstruct leaves rows
// untouched and returns an [InvalidRowsError] listing all of them.
func (r *Reconstructor) Reconstruct(rows [][]byte) error {
	if want := r.Want(); want > 0 {
		return fmt.Errorf("%w: need %d more rows", ErrNotEnoughRows, want)
	}
	if err := r.verifyOriginals(rows); err != nil {
		return err
	}
	if err := r.coder.enc.ReconstructData(rows); err != nil {
		return fmt.Errorf("reconstructing original rows: %w", err)
	}
	return nil
}

// verify checks proofs against r.commitment. Fast path: one atomic load and a
// concurrent-safe verifyDeferred against the cached RLC. Slow path: serialize on
// verifierMu, install this caller's RLC root via setRLCRoot, and only mark it
// cached once verifyDeferred fully validates a batch against the commitment.
// The full check keeps a garbage original row of another size from fixing the
// row size, which would make every honest row fail.
func (r *Reconstructor) verify(rlc rlc.Vector, proofs []*RowProof) error {
	if r.verifierRLC.Load() {
		return r.verifier.verifyDeferred(r.commitment, proofs, r.checkOriginals)
	}

	r.verifierMu.Lock()
	defer r.verifierMu.Unlock()
	if r.verifierRLC.Load() {
		// another caller installed a validated RLC while we waited for the lock
		return r.verifier.verifyDeferred(r.commitment, proofs, r.checkOriginals)
	}
	if err := r.verifier.setRLCRoot(rlc); err != nil {
		return err
	}
	if err := r.verifier.verifyDeferred(r.commitment, proofs, true); err != nil {
		return err
	}
	for _, p := range proofs {
		if p.Index < r.coder.config.K {
			r.checked[p.Index] = true
		}
	}
	r.verifierRLC.Store(true)
	return nil
}

// verifyOriginals runs the deferred RLC check over the original rows present in
// rows, skipping rejected and already checked ones.
func (r *Reconstructor) verifyOriginals(rows [][]byte) error {
	k := r.coder.config.K
	if len(rows) < k {
		return fmt.Errorf("expected at least %d rows, got %d", k, len(rows))
	}
	var present [][]byte
	var indices []int
	for i, row := range rows[:k] {
		if len(row) > 0 && !r.rejected[i] && !r.checked[i] {
			present = append(present, row)
			indices = append(indices, i)
		}
	}
	if len(present) == 0 {
		return nil
	}
	return r.verifier.verifyOriginalRLCs(present, indices)
}
