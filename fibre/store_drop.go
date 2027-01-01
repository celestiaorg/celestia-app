package fibre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	pebbledb "github.com/cockroachdb/pebble/v2"
)

// DropMarkersOptions selects one backend and controls whether cleanup is applied.
type DropMarkersOptions struct {
	Backend   string
	Apply     bool
	ForceLive bool
	Limit     int // Zero uses DefaultDropMarkersLimit.
}

// DropMarkersReport describes selected markers and the payloads their removal leaves behind.
type DropMarkersReport struct {
	Markers       int
	RecordedBytes uint64
	ObjectKeys    []string
	EmptiedPacks  []string
	Skipped       map[string]int
	Limited       bool // More markers may remain; an exact remaining count is not computed.
}

type dropPruneEntry struct {
	key       string
	at        time.Time
	ambiguous bool
}

type dropCandidate struct {
	key, prune string
	hash       []byte
	size       uint64
	objectKey  string
	pack       [packIDSize]byte
}

const (
	dropIdentitySize = 4*sha256.Size + 1 // commitment, separator, promise hash
	// DefaultDropMarkersLimit bounds candidate verification and report memory.
	DefaultDropMarkersLimit = 10_000
	maxDropBatchBytes       = 32 << 20
)

// DropStoreMarkers previews or atomically removes offline Fibre metadata without accessing payloads.
// In apply mode, a nonempty report means the cleanup committed, even if closing the store failed.
func DropStoreMarkers(ctx context.Context, path string, opts DropMarkersOptions, now time.Time) (report DropMarkersReport, err error) {
	switch opts.Backend {
	case storageBackendObject, storageBackendPacked, storageBackendInvalid:
	default:
		return report, errors.New("backend must be object, packed, or invalid")
	}
	exists, err := pebbleStoreExists(path)
	if err != nil {
		return report, err
	}
	if !exists {
		return report, fmt.Errorf("no Fibre store found at %s", path)
	}
	db, err := pebbledb.Open(path, &pebbledb.Options{ReadOnly: !opts.Apply, ErrorIfNotExists: true})
	if err != nil {
		return report, fmt.Errorf("opening store for marker cleanup; stop the Fibre server first: %w", err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("closing marker cleanup store: %w", closeErr))
		}
	}()

	if opts.Limit < 0 {
		return report, errors.New("limit must be positive")
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultDropMarkersLimit
	}
	var object *objectBackend
	if opts.Backend == storageBackendObject {
		object, err = readDropObjectBackend(db)
		if err != nil {
			return report, err
		}
	}
	report.Skipped = make(map[string]int)
	for start := ""; ; {
		candidates, next, err := scanDropCandidates(ctx, db, opts, start, report.Skipped)
		more := next != ""
		if err != nil {
			return DropMarkersReport{}, err
		}
		prune, seenHashes, packRefs, err := verifyDropCandidates(ctx, db, candidates)
		if err != nil {
			return DropMarkersReport{}, err
		}
		batch := db.NewBatch()
		err = stageDropCandidates(ctx, db, batch, &report, candidates, prune, seenHashes, packRefs, object, opts, now.UTC().Truncate(time.Minute))
		if err == nil {
			err = ctx.Err()
		}
		if err == nil && opts.Apply && report.Markers > 0 {
			err = batch.Commit(pebbledb.Sync)
		}
		report.Limited = report.Limited || more
		// Close before advancing to another window; skipped windows must not accumulate batches.
		closeErr := batch.Close()
		if err != nil {
			return DropMarkersReport{}, fmt.Errorf("marker cleanup: %w", err)
		}
		if closeErr != nil {
			return report, fmt.Errorf("closing marker cleanup batch: %w", closeErr)
		}
		if report.Markers > 0 || !more {
			return report, nil
		}
		// Advance past unsafe windows rather than repeatedly selecting the same skipped records.
		start = next
		report.Limited = false
	}
}

func stageDropCandidates(ctx context.Context, db *pebbledb.DB, batch *pebbledb.Batch, report *DropMarkersReport, candidates []dropCandidate, prune map[string]dropPruneEntry, seenHashes map[string]int, packRefs map[[packIDSize]byte]int, object *objectBackend, opts DropMarkersOptions, cutoff time.Time) error {
	packs := make(map[[packIDSize]byte][]dropCandidate)
	for _, c := range candidates {
		commitment, _, _ := parseShardKey(c.key)
		entry := prune[c.key]
		c.prune = entry.key
		if reason := checkDropCandidate(&c, commitment, entry, object, opts, cutoff); reason != "" {
			report.Skipped[reason]++
			continue
		}
		if seenHashes[string(c.hash)] != 1 {
			report.Skipped["promise hash shared by multiple shard keys"]++
			continue
		}
		if opts.Backend == storageBackendPacked {
			packs[c.pack] = append(packs[c.pack], c)
		} else if err := addDropCandidate(batch, report, c); err != nil {
			return err
		}
	}
	for _, pack := range slices.SortedFunc(maps.Keys(packs), func(a, b [packIDSize]byte) int {
		return bytes.Compare(a[:], b[:])
	}) {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Admit an entire pack update, including its membership change, or none of it.
		group := db.NewBatch()
		part := DropMarkersReport{Skipped: make(map[string]int)}
		err := dropPackMembers(db, group, &part, pack, packs[pack], packRefs[pack])
		fits := group.Len() <= maxDropBatchBytes-batch.Len()
		if err == nil && fits {
			if part.RecordedBytes > math.MaxUint64-report.RecordedBytes {
				err = errors.New("recorded marker bytes overflow")
			} else {
				err = batch.Apply(group, nil)
			}
		}
		err = errors.Join(err, group.Close())
		if err != nil {
			return err
		}
		if !fits {
			report.Limited = true
			break
		}
		report.Markers += part.Markers
		report.RecordedBytes += part.RecordedBytes
		report.EmptiedPacks = append(report.EmptiedPacks, part.EmptiedPacks...)
		for reason, count := range part.Skipped {
			report.Skipped[reason] += count
		}
	}
	return nil
}

// Discover only a bounded window. Verification still reads the complete keyspaces.
func scanDropCandidates(ctx context.Context, db *pebbledb.DB, opts DropMarkersOptions, start string, skipped map[string]int) ([]dropCandidate, string, error) {
	var candidates []dropCandidate
	next := ""
	limit := min(opts.Limit, DefaultDropMarkersLimit)
	err := scanDropKeys(ctx, db, shardKeyPrefix, start, 1024, func(key, value []byte) bool {
		if len(key) != len(shardKeyPrefix)+dropIdentitySize {
			if opts.Backend == storageBackendInvalid {
				skipped["invalid shard key"]++
			}
			return true
		}
		keyText := string(key)
		c, hash, ok := parseShardKey(keyText)
		backend, size, pack, _ := classifyShardMarker(value)
		if !ok {
			backend = storageBackendInvalid
		}
		if backend != opts.Backend {
			return true
		}
		if !ok || len(hash) != sha256.Size || !bytes.Equal(key, shardKey(c, hash)) {
			skipped["invalid shard key"]++
			return true
		}
		if len(candidates) == limit {
			next = keyText
			return false
		}
		candidates = append(candidates, dropCandidate{key: keyText, hash: hash, size: uint64(size), pack: pack})
		return true
	})
	return candidates, next, err
}

func verifyDropCandidates(ctx context.Context, db *pebbledb.DB, candidates []dropCandidate) (map[string]dropPruneEntry, map[string]int, map[[packIDSize]byte]int, error) {
	prune := make(map[string]dropPruneEntry, len(candidates))
	seenHashes := make(map[string]int, len(candidates))
	packRefs := make(map[[packIDSize]byte]int)
	for _, c := range candidates {
		prune[c.key] = dropPruneEntry{}
		seenHashes[string(c.hash)] = 0
		packRefs[c.pack] = 0
	}
	if len(candidates) == 0 {
		return prune, seenHashes, packRefs, nil
	}
	err := scanDropKeys(ctx, db, shardKeyPrefix, "", 1024, func(key, value []byte) bool {
		countDropPackReference(packRefs, value)
		if len(key) == len(shardKeyPrefix)+dropIdentitySize {
			_, hash, ok := parseShardKey(string(key))
			if _, tracked := seenHashes[string(hash)]; ok && tracked {
				seenHashes[string(hash)]++
			}
		}
		return true
	})
	if err == nil {
		err = indexDropPruneEntries(ctx, db, prune)
	}
	return prune, seenHashes, packRefs, err
}

func checkDropCandidate(candidate *dropCandidate, commitment Commitment, entry dropPruneEntry, object *objectBackend, opts DropMarkersOptions, cutoff time.Time) string {
	if entry.ambiguous || (entry.key == "" && opts.Backend != storageBackendInvalid) {
		return "missing or ambiguous prune entry"
	}
	if opts.Backend != storageBackendInvalid && !opts.ForceLive && !entry.at.Before(cutoff) {
		return "unexpired (requires --force-live)"
	}
	if opts.Backend != storageBackendObject {
		return ""
	}
	if object == nil {
		return "missing or invalid saved object namespace"
	}
	candidate.objectKey = object.objectKey(commitment, candidate.hash)
	if len(candidate.objectKey) > 1024 {
		return "object key exceeds 1024 bytes"
	}
	return ""
}

func indexDropPruneEntries(ctx context.Context, db *pebbledb.DB, entries map[string]dropPruneEntry) error {
	return scanDropKeys(ctx, db, "/prune/", "", 0, func(key, _ []byte) bool {
		if len(key) < len("/prune/")+dropIdentitySize {
			return true
		}
		sep := len(key) - dropIdentitySize - 1
		if key[sep] != '/' {
			return true
		}
		c, hash, ok := parseShardKey(shardKeyPrefix + string(key[sep+1:]))
		if !ok || len(hash) != sha256.Size {
			return true
		}
		id := string(shardKey(c, hash))
		previous, tracked := entries[id]
		if !tracked {
			return true
		}
		duplicate := previous.key != "" || previous.ambiguous
		if sep != len("/prune/")+len("200601021504") {
			entries[id] = dropPruneEntry{ambiguous: true}
			return true
		}
		text := string(key)
		at, validTime := parsePruneTime(text)
		entries[id] = dropPruneEntry{
			key: text, at: at,
			ambiguous: duplicate || !validTime || !bytes.Equal(key, pruneKey(at, c, hash)),
		}
		return true
	})
}

func countDropPackReference(refs map[[packIDSize]byte]int, value []byte) {
	if len(value) >= packedMarkerSize && value[0] == shardMarkerVersion && shardBackendTag(value[1]) == packedObjectBackendTag {
		// An identifiable reference can block an orphan report even if its offset is corrupt.
		var pack [packIDSize]byte
		copy(pack[:], value[packedMarkerSize-packIDSize:packedMarkerSize])
		if _, tracked := refs[pack]; tracked {
			refs[pack]++
		}
	}
}

func readDropObjectBackend(db *pebbledb.DB) (*objectBackend, error) {
	ns, found, err := readDropObjectNamespace(db)
	if err != nil && !errors.Is(err, ErrStoreIntegrity) {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &objectBackend{namespace: ns}, nil
}

func readDropObjectNamespace(db *pebbledb.DB) (objectNamespace, bool, error) {
	data, err := getDropValue(db, []byte(objectNamespaceKey), 16<<10)
	if errors.Is(err, pebbledb.ErrNotFound) {
		return objectNamespace{}, false, nil
	}
	if err != nil {
		return objectNamespace{}, false, fmt.Errorf("reading object namespace: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return objectNamespace{}, false, fmt.Errorf("%w: invalid object namespace", ErrStoreIntegrity)
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		field, ok := key.(string)
		if err != nil || !ok || seen[field] {
			return objectNamespace{}, false, fmt.Errorf("%w: invalid or duplicate object namespace field", ErrStoreIntegrity)
		}
		switch field {
		case "endpoint", "bucket", "prefix", "chain_id", "validator_address":
		default:
			return objectNamespace{}, false, fmt.Errorf("%w: unexpected object namespace field %q", ErrStoreIntegrity, field)
		}
		seen[field] = true
		var value string
		if err := dec.Decode(&value); err != nil {
			return objectNamespace{}, false, fmt.Errorf("%w: decoding object namespace: %v", ErrStoreIntegrity, err)
		}
	}
	ns, err := decodeObjectNamespace(data)
	if err != nil {
		return ns, false, err
	}
	for _, component := range []string{ns.ChainID, ns.ValidatorAddress} {
		if component == "." || component == ".." || strings.Contains(component, "/") {
			return ns, false, fmt.Errorf("%w: invalid object namespace path component", ErrStoreIntegrity)
		}
	}
	return ns, true, nil
}

func scanDropKeys(ctx context.Context, db *pebbledb.DB, prefix, start string, maxValue int, visit func(key, value []byte) bool) (err error) {
	lower := []byte(prefix)
	iter, err := db.NewIter(&pebbledb.IterOptions{LowerBound: lower, UpperBound: prefixUpperBound(lower)})
	if err != nil {
		return fmt.Errorf("opening %s iterator: %w", prefix, err)
	}
	defer func() { err = errors.Join(err, iter.Close()) }()
	valid := iter.First()
	if start != "" {
		valid = iter.SeekGE([]byte(start))
	}
	for ; valid; valid = iter.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var value []byte
		if maxValue > 0 {
			value, err = boundedDropValue(iter, maxValue)
			if err != nil {
				return fmt.Errorf("reading %s value: %w", prefix, err)
			}
		}
		if !visit(iter.Key(), value) {
			break
		}
	}
	return iter.Error()
}

func getDropValue(db *pebbledb.DB, key []byte, maxValue int) (data []byte, err error) {
	iter, err := db.NewIter(&pebbledb.IterOptions{LowerBound: key, UpperBound: append(slices.Clone(key), 0)})
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, iter.Close()) }()
	if !iter.First() {
		if err := iter.Error(); err != nil {
			return nil, err
		}
		return nil, pebbledb.ErrNotFound
	}
	value, err := boundedDropValue(iter, maxValue)
	return slices.Clone(value), err
}

func boundedDropValue(iter *pebbledb.Iterator, maxValue int) ([]byte, error) {
	lazy := iter.LazyValue()
	if lazy.Len() > maxValue {
		return nil, fmt.Errorf("%w: value exceeds %d bytes", ErrStoreIntegrity, maxValue)
	}
	return iter.ValueAndErr()
}

func addDropCandidate(batch *pebbledb.Batch, report *DropMarkersReport, c dropCandidate) error {
	if c.size > math.MaxUint64-report.RecordedBytes {
		return errors.New("recorded marker bytes overflow")
	}
	for _, key := range [][]byte{[]byte(c.key), promiseKey(c.hash), []byte(c.prune)} {
		if len(key) != 0 {
			if err := stageDropRecord(batch, key, nil); err != nil {
				return fmt.Errorf("staging marker cleanup for %q: %w", key, err)
			}
		}
	}
	report.Markers++
	report.RecordedBytes += c.size
	if c.objectKey != "" {
		report.ObjectKeys = append(report.ObjectKeys, c.objectKey)
	}
	return nil
}

func dropPackMembers(db *pebbledb.DB, batch *pebbledb.Batch, report *DropMarkersReport, pack [packIDSize]byte, group []dropCandidate, refs int) error {
	key := packMetaKey(pack)
	data, err := getDropValue(db, key, 4+maxShardsPerObject*packedMemberSize)
	if errors.Is(err, pebbledb.ErrNotFound) {
		report.Skipped["missing pack membership"] += len(group)
		return nil
	}
	if errors.Is(err, ErrStoreIntegrity) {
		report.Skipped["invalid pack membership"] += len(group)
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %q: %w", key, err)
	}
	members, err := decodePackMembers(data)
	if err != nil {
		report.Skipped["invalid pack membership"] += len(group)
		return nil
	}
	found := make(map[string]bool, len(members))
	for _, hash := range members {
		if _, duplicate := found[string(hash)]; duplicate {
			report.Skipped["invalid pack membership"] += len(group)
			return nil
		}
		found[string(hash)] = true
	}
	selected := group[:0]
	for _, c := range group {
		if _, ok := found[string(c.hash)]; !ok {
			report.Skipped["promise hash not in pack membership"]++
			continue
		}
		found[string(c.hash)] = false
		selected = append(selected, c)
	}
	if len(selected) == len(members) && refs > len(selected) {
		report.Skipped["pack still referenced by other shard markers"] += len(selected)
		return nil
	}
	for _, c := range selected {
		if err := addDropCandidate(batch, report, c); err != nil {
			return err
		}
	}
	switch {
	case len(selected) == 0:
		return nil
	case len(selected) == len(members):
		report.EmptiedPacks = append(report.EmptiedPacks, hex.EncodeToString(pack[:]))
		return stageDropRecord(batch, key, nil)
	default:
		remaining := slices.DeleteFunc(members, func(hash []byte) bool { return !found[string(hash)] })
		return stageDropRecord(batch, key, encodePackMembers(remaining))
	}
}

func stageDropRecord(batch *pebbledb.Batch, key, value []byte) error {
	const recordOverhead = 11 // kind and two maximum-length uint32 varints
	if len(key)+len(value)+recordOverhead > maxDropBatchBytes-batch.Len() {
		return fmt.Errorf("cleanup batch exceeds %d bytes; no cleanup applied", maxDropBatchBytes)
	}
	if value == nil {
		return batch.Delete(key, nil)
	}
	return batch.Set(key, value, nil)
}
