package fibre

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"

	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/stretchr/testify/require"
)

func TestDropStoreMarkersPacked(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 30, 0, time.UTC)
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	commitment := Commitment{1}
	pack := [packIDSize]byte{1}
	hashes := make([][]byte, 0, 3)
	for i := range 3 {
		hash := bytes.Repeat([]byte{byte(i + 1)}, sha256.Size)
		hashes = append(hashes, hash)
		expiry := now.Add(-time.Minute)
		if i == 2 {
			expiry = now
		}
		require.NoError(t, db.Set(shardKey(commitment, hash), encodePackedShardMarker(10, int64(i)*10, pack), nil))
		require.NoError(t, db.Set(promiseKey(hash), []byte{1}, nil))
		require.NoError(t, db.Set(pruneKey(expiry, commitment, hash), nil, nil))
	}
	require.NoError(t, db.Set(packMetaKey(pack), encodePackMembers(hashes), nil))
	require.NoError(t, db.Close())

	opts := DropMarkersOptions{Backend: "packed"}
	report, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, 2, report.Markers)
	require.Equal(t, uint64(20), report.RecordedBytes)
	require.Empty(t, report.EmptiedPacks)
	checkDropRecords(t, path, true, shardKey(commitment, hashes[0]), promiseKey(hashes[0]), packMetaKey(pack))

	opts.Apply = true
	report, err = DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, 2, report.Markers)
	checkDropRecords(t, path, false, shardKey(commitment, hashes[0]), promiseKey(hashes[0]), pruneKey(now.Add(-time.Minute), commitment, hashes[0]))
	checkDropRecords(t, path, true, shardKey(commitment, hashes[2]), packMetaKey(pack))

	opts.ForceLive = true
	db, err = pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	data, closer, err := db.Get(packMetaKey(pack))
	require.NoError(t, err)
	members, err := decodePackMembers(data)
	require.NoError(t, err)
	require.Equal(t, hashes[2:], members)
	require.NoError(t, closer.Close())
	require.NoError(t, db.Set(packMetaKey(pack), []byte{0, 0, 0, 1}, nil))
	require.NoError(t, db.Close())
	report, err = DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Zero(t, report.Markers)
	require.Equal(t, 1, report.Skipped["invalid pack membership"])
	checkDropRecords(t, path, true, shardKey(commitment, hashes[2]), packMetaKey(pack))

	db, err = pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	require.NoError(t, db.Set(packMetaKey(pack), encodePackMembers(hashes[2:]), nil))
	require.NoError(t, db.Close())
	report, err = DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, 1, report.Markers)
	require.Equal(t, []string{hex.EncodeToString(pack[:])}, report.EmptiedPacks)
	checkDropRecords(t, path, false, shardKey(commitment, hashes[2]), packMetaKey(pack))
}

func TestDropStoreMarkersSkipsUnsafeMetadata(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	c := Commitment{1}
	missing := bytes.Repeat([]byte{1}, sha256.Size)
	conflict := bytes.Repeat([]byte{2}, sha256.Size)
	invalid := bytes.Repeat([]byte{3}, sha256.Size)
	local := bytes.Repeat([]byte{4}, sha256.Size)
	malformedPrune := bytes.Repeat([]byte{5}, sha256.Size)
	missingTimestamp := bytes.Repeat([]byte{6}, sha256.Size)
	for _, hash := range [][]byte{missing, conflict, malformedPrune, missingTimestamp} {
		require.NoError(t, db.Set(shardKey(c, hash), encodeShardMarkerForBackend(objectBackendTag, 10), nil))
	}
	require.NoError(t, db.Set(pruneKey(now.Add(-time.Hour), c, conflict), nil, nil))
	require.NoError(t, db.Set(pruneKey(now.Add(time.Hour), c, conflict), nil, nil))
	require.NoError(t, db.Set(pruneKey(now.Add(-time.Hour), c, malformedPrune), nil, nil))
	require.NoError(t, db.Set([]byte("/prune/bad/time/"+c.String()+"/"+hex.EncodeToString(malformedPrune)), nil, nil))
	require.NoError(t, db.Set(pruneKey(now.Add(-time.Hour), c, missingTimestamp), nil, nil))
	require.NoError(t, db.Set([]byte("/prune/"+c.String()+"/"+hex.EncodeToString(missingTimestamp)), nil, nil))
	cfg := testObjectStorageConfig()
	cfg.ChainID, cfg.ValidatorAddress = "test-chain", "test-validator"
	require.NoError(t, saveObjectNamespace(db, cfg.canonical()))
	require.NoError(t, db.Set(shardKey(c, invalid), []byte{1}, nil))
	require.NoError(t, db.Set(promiseKey(invalid), []byte{1}, nil))
	require.NoError(t, db.Set(shardKey(c, local), nil, nil))
	unreadable := []byte("/shard/bad")
	require.NoError(t, db.Set(unreadable, []byte{1}, nil))
	require.NoError(t, db.Close())

	report, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "object", Apply: true, ForceLive: true}, now)
	require.NoError(t, err)
	require.Zero(t, report.Markers)
	require.Equal(t, 4, report.Skipped["missing or ambiguous prune entry"])
	report, err = DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "invalid", Apply: true}, now)
	require.NoError(t, err)
	require.Equal(t, 1, report.Markers)
	require.NotEmpty(t, report.Skipped)
	checkDropRecords(t, path, false, shardKey(c, invalid), promiseKey(invalid))
	checkDropRecords(t, path, true, unreadable, shardKey(c, local), shardKey(c, missing), shardKey(c, conflict), shardKey(c, malformedPrune), shardKey(c, missingTimestamp))
}

func TestDropStoreMarkersReportsObjectKey(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	c := Commitment{1}
	hash := bytes.Repeat([]byte{1}, sha256.Size)
	marker := shardKey(c, hash)
	prune := pruneKey(now.Add(-time.Minute), c, hash)
	require.NoError(t, db.Set(marker, encodeShardMarkerForBackend(objectBackendTag, 12), nil))
	require.NoError(t, db.Set(prune, nil, nil))
	require.NoError(t, db.Set(promiseKey(hash), []byte{1}, nil))
	cfg := testObjectStorageConfig()
	cfg.ChainID, cfg.ValidatorAddress = "test-chain", "test-validator"
	require.NoError(t, saveObjectNamespace(db, cfg.canonical()))

	opts := DropMarkersOptions{Backend: "object", Apply: true}
	_, err = DropStoreMarkers(t.Context(), path, opts, now)
	require.ErrorContains(t, err, "stop the Fibre server first")
	require.NoError(t, db.Close())

	// With one prune key and one shard key, the third check is after staging.
	cancellable, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &cancelDropContext{Context: cancellable, cancel: cancel, remaining: 3}
	_, err = DropStoreMarkers(ctx, path, opts, now)
	require.ErrorIs(t, err, context.Canceled)
	checkDropRecords(t, path, true, marker, prune, promiseKey(hash))

	report, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, []string{"fibre/test-chain/test-validator/shards/" + c.String() + "-" + hex.EncodeToString(hash)}, report.ObjectKeys)
	require.Equal(t, uint64(12), report.RecordedBytes)
	checkDropRecords(t, path, false, marker, prune, promiseKey(hash))
	checkDropRecords(t, path, true, []byte(objectNamespaceKey))
}

type cancelDropContext struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (c *cancelDropContext) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestDropStoreMarkersDoesNotEmptyPackWithUnindexedReference(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	c, pack := Commitment{1}, [packIDSize]byte{1}
	hash := bytes.Repeat([]byte{1}, sha256.Size)
	other := bytes.Repeat([]byte{2}, sha256.Size)
	marker, prune := shardKey(c, hash), pruneKey(now.Add(-time.Minute), c, hash)
	require.NoError(t, db.Set(marker, encodePackedShardMarker(10, 0, pack), nil))
	require.NoError(t, db.Set(shardKey(c, other), append(encodePackedShardMarker(10, maxPackedObjectBytes, pack), 0), nil))
	require.NoError(t, db.Set(prune, nil, nil))
	require.NoError(t, db.Set(packMetaKey(pack), encodePackMembers([][]byte{hash}), nil))
	require.NoError(t, db.Close())

	report, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "packed", Apply: true}, now)
	require.NoError(t, err)
	require.Zero(t, report.Markers)
	require.Empty(t, report.EmptiedPacks)
	checkDropRecords(t, path, true, marker, prune, packMetaKey(pack))
}

func TestDropStoreMarkersLargeScansAndValueLimit(t *testing.T) {
	const scanLimit = 250_000
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	c, hash := Commitment{1}, make([]byte, sha256.Size)
	marker, prune, promise := shardKey(c, hash), pruneKey(now.Add(-time.Minute), c, hash), promiseKey(hash)
	opts := DropMarkersOptions{Backend: "invalid", Apply: true}

	for _, tt := range []struct {
		name, prefix, want string
		filler             int
		extraValue         []byte
	}{
		{"prune scan", "/prune/", "", scanLimit, nil},
		{"shard scan", "/shard/", "", scanLimit, nil},
		{"marker value", "/shard/", "value exceeds 1024 bytes", 0, make([]byte, 1025)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := t.TempDir()
			db, err := pebbledb.Open(path, &pebbledb.Options{})
			require.NoError(t, err)
			batch := db.NewBatch()
			require.NoError(t, batch.Set(marker, make([]byte, 1024), nil))
			require.NoError(t, batch.Set(prune, nil, nil))
			require.NoError(t, batch.Set(promise, []byte{1}, nil))
			for i := range tt.filler {
				var fillerHash [sha256.Size]byte
				binary.BigEndian.PutUint32(fillerHash[:], uint32(i+1))
				key := shardKey(Commitment{2}, fillerHash[:])
				if tt.prefix == "/prune/" {
					key = pruneKey(now, Commitment{2}, fillerHash[:])
				}
				require.NoError(t, batch.Set(key, nil, nil))
			}
			extra := []byte(tt.prefix + "zz")
			require.NoError(t, batch.Set(extra, tt.extraValue, nil))
			require.NoError(t, batch.Commit(pebbledb.Sync))
			require.NoError(t, batch.Close())
			require.NoError(t, db.Close())

			if tt.extraValue == nil {
				report, err := DropStoreMarkers(t.Context(), path, opts, now)
				require.NoError(t, err)
				require.Equal(t, 1, report.Markers)
				checkDropRecords(t, path, false, marker, prune, promise)
				return
			}
			checkDropLimitLeavesStoreUnchanged(t, path, opts, now, tt.want)

			db, err = pebbledb.Open(path, &pebbledb.Options{})
			require.NoError(t, err)
			require.NoError(t, db.Delete(extra, pebbledb.Sync))
			require.NoError(t, db.Close())
			report, err := DropStoreMarkers(t.Context(), path, opts, now)
			require.NoError(t, err)
			require.Equal(t, 1, report.Markers)
			checkDropRecords(t, path, false, marker, prune, promise)
		})
	}
}

func TestDropStoreMarkersBatchLimit(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	expiry := now.Add(-time.Minute)
	var hash [sha256.Size]byte
	batch := db.NewBatch()
	// Three canonical deletions per marker exceed 32 MiB before either scan reaches its cap.
	for i := range 100_000 {
		binary.BigEndian.PutUint32(hash[:], uint32(i))
		require.NoError(t, batch.Set(shardKey(Commitment{1}, hash[:]), []byte{1}, nil))
		require.NoError(t, batch.Set(pruneKey(expiry, Commitment{1}, hash[:]), nil, nil))
		require.NoError(t, batch.Set(promiseKey(hash[:]), []byte{1}, nil))
	}
	require.NoError(t, batch.Commit(pebbledb.Sync))
	require.NoError(t, batch.Close())
	require.NoError(t, db.Close())
	before := dropStoreDigest(t, path)
	preview, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "invalid"}, now)
	require.NoError(t, err)
	require.Positive(t, preview.Markers)
	require.Less(t, preview.Markers, 100_000)
	require.Equal(t, before, dropStoreDigest(t, path))
	applied, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "invalid", Apply: true}, now)
	require.NoError(t, err)
	require.Equal(t, preview, applied)
}

func TestStageDropRecordBatchBoundary(t *testing.T) {
	const limit = 32 << 20
	const recordOverhead = 11
	var batch pebbledb.Batch
	defer func() { require.NoError(t, batch.Close()) }()
	key := []byte("key")
	atLimit := limit - batch.Len() - len(key) - recordOverhead
	value := make([]byte, atLimit+1)
	require.ErrorContains(t, stageDropRecord(&batch, key, value), "cleanup batch exceeds 33554432 bytes")
	require.Zero(t, batch.Count())
	require.NoError(t, stageDropRecord(&batch, key, value[:atLimit]))
	require.EqualValues(t, 1, batch.Count())
}

func checkDropLimitLeavesStoreUnchanged(t *testing.T, path string, opts DropMarkersOptions, now time.Time, want string) {
	t.Helper()
	before := dropStoreDigest(t, path)
	report, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.ErrorContains(t, err, want)
	require.Equal(t, DropMarkersReport{}, report)
	require.Equal(t, before, dropStoreDigest(t, path))
}

func dropStoreDigest(t *testing.T, path string) []byte {
	t.Helper()
	db, err := pebbledb.Open(path, &pebbledb.Options{ReadOnly: true})
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	iter, err := db.NewIter(nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, iter.Close()) }()
	h := sha256.New()
	var size [binary.MaxVarintLen64]byte
	for iter.First(); iter.Valid(); iter.Next() {
		value, err := iter.ValueAndErr()
		require.NoError(t, err)
		for _, data := range [][]byte{iter.Key(), value} {
			h.Write(binary.AppendUvarint(size[:0], uint64(len(data))))
			h.Write(data)
		}
	}
	require.NoError(t, iter.Error())
	return h.Sum(nil)
}

func checkDropRecords(t *testing.T, path string, present bool, keys ...[]byte) {
	t.Helper()
	db, err := pebbledb.Open(path, &pebbledb.Options{ReadOnly: true})
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	for _, key := range keys {
		_, closer, err := db.Get(key)
		if present {
			require.NoError(t, err, "%q", key)
			require.NoError(t, closer.Close())
		} else {
			require.ErrorIs(t, err, pebbledb.ErrNotFound, "%q", key)
		}
	}
}

func TestDropStoreMarkersLimitedPackedDrain(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	c, pack := Commitment{1}, [packIDSize]byte{1}
	hashes := make([][]byte, 0, 5)
	for i := range 5 {
		hash := bytes.Repeat([]byte{byte(i + 1)}, sha256.Size)
		hashes = append(hashes, hash)
		require.NoError(t, db.Set(shardKey(c, hash), encodePackedShardMarker(10, int64(i)*10, pack), nil))
		require.NoError(t, db.Set(pruneKey(now.Add(-time.Minute), c, hash), nil, nil))
		require.NoError(t, db.Set(promiseKey(hash), []byte{1}, nil))
	}
	require.NoError(t, db.Set(packMetaKey(pack), encodePackMembers(hashes), nil))
	require.NoError(t, db.Close())
	opts := DropMarkersOptions{Backend: "packed", Limit: 2}
	for removed := 0; removed < len(hashes); {
		before := dropStoreDigest(t, path)
		opts.Apply = false
		preview, err := DropStoreMarkers(t.Context(), path, opts, now)
		require.NoError(t, err)
		require.Equal(t, min(2, len(hashes)-removed), preview.Markers)
		require.Equal(t, removed+preview.Markers < len(hashes), preview.Limited)
		require.Equal(t, before, dropStoreDigest(t, path))
		opts.Apply = true
		applied, err := DropStoreMarkers(t.Context(), path, opts, now)
		require.NoError(t, err)
		require.Equal(t, preview, applied)
		for _, hash := range hashes[removed : removed+applied.Markers] {
			checkDropRecords(t, path, false, shardKey(c, hash), promiseKey(hash), pruneKey(now.Add(-time.Minute), c, hash))
		}
		removed += applied.Markers
		if removed == len(hashes) {
			require.Equal(t, []string{hex.EncodeToString(pack[:])}, applied.EmptiedPacks)
			checkDropRecords(t, path, false, packMetaKey(pack))
		} else {
			require.Empty(t, applied.EmptiedPacks)
			db, err := pebbledb.Open(path, &pebbledb.Options{ReadOnly: true})
			require.NoError(t, err)
			data, err := getDropValue(db, packMetaKey(pack), 1024)
			require.NoError(t, err)
			members, err := decodePackMembers(data)
			require.NoError(t, err)
			require.Equal(t, hashes[removed:], members)
			require.NoError(t, db.Close())
		}
	}
	report, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Zero(t, report.Markers)
	require.False(t, report.Limited)
}

func TestDropStoreMarkersVerifiesBeyondWindow(t *testing.T) {
	for _, conflict := range []string{"shared promise", "ambiguous prune", "extra pack reference"} {
		t.Run(conflict, func(t *testing.T) {
			path := t.TempDir()
			db, err := pebbledb.Open(path, &pebbledb.Options{})
			require.NoError(t, err)
			now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
			c := Commitment{1}
			unsafeHash := bytes.Repeat([]byte{1}, sha256.Size)
			goodHash := bytes.Repeat([]byte{2}, sha256.Size)
			for i, hash := range [][]byte{unsafeHash, goodHash} {
				pack := [packIDSize]byte{byte(i + 1)}
				require.NoError(t, db.Set(shardKey(c, hash), encodePackedShardMarker(10, 0, pack), nil))
				require.NoError(t, db.Set(pruneKey(now.Add(-time.Minute), c, hash), nil, nil))
				require.NoError(t, db.Set(promiseKey(hash), []byte{1}, nil))
				require.NoError(t, db.Set(packMetaKey(pack), encodePackMembers([][]byte{hash}), nil))
			}
			switch conflict {
			case "shared promise":
				require.NoError(t, db.Set(shardKey(Commitment{2}, unsafeHash), nil, nil))
			case "ambiguous prune":
				require.NoError(t, db.Set(pruneKey(now.Add(time.Hour), c, unsafeHash), nil, nil))
			case "extra pack reference":
				require.NoError(t, db.Set([]byte("/shard/zz"), encodePackedShardMarker(10, 0, [packIDSize]byte{1}), nil))
			}
			require.NoError(t, db.Close())
			report, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "packed", Apply: true, Limit: 1}, now)
			require.NoError(t, err)
			require.Equal(t, 1, report.Markers) // The skipped first window must not starve the safe second window.
			require.NotEmpty(t, report.Skipped)
			checkDropRecords(t, path, true, shardKey(c, unsafeHash), promiseKey(unsafeHash), packMetaKey([packIDSize]byte{1}))
			checkDropRecords(t, path, false, shardKey(c, goodHash), promiseKey(goodHash), packMetaKey([packIDSize]byte{2}))
		})
	}
}

func TestDropStoreMarkersLargePackedDrain(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	batch := db.NewBatch()
	const count, perPack = 95_000, 1000
	for start := 0; start < count; start += perPack {
		var pack [packIDSize]byte
		binary.BigEndian.PutUint32(pack[:], uint32(start/perPack))
		var hashes [][]byte
		for i := start; i < start+perPack; i++ {
			hash := make([]byte, sha256.Size)
			binary.BigEndian.PutUint32(hash, uint32(i))
			hashes = append(hashes, hash)
			require.NoError(t, batch.Set(shardKey(Commitment{1}, hash), encodePackedShardMarker(10, int64(i-start)*10, pack), nil))
			require.NoError(t, batch.Set(pruneKey(now.Add(-time.Minute), Commitment{1}, hash), nil, nil))
			require.NoError(t, batch.Set(promiseKey(hash), []byte{1}, nil))
		}
		require.NoError(t, batch.Set(packMetaKey(pack), encodePackMembers(hashes), nil))
	}
	require.NoError(t, batch.Commit(pebbledb.Sync))
	require.NoError(t, batch.Close())
	require.NoError(t, db.Close())
	preview, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "packed"}, now)
	require.NoError(t, err)
	require.Equal(t, DefaultDropMarkersLimit, preview.Markers)
	require.True(t, preview.Limited)
	removed, emptied := 0, 0
	for run := range 20 {
		report, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "packed", Apply: true}, now)
		require.NoError(t, err)
		if run == 0 {
			require.Equal(t, preview, report)
		}
		removed += report.Markers
		emptied += len(report.EmptiedPacks)
		if !report.Limited {
			break
		}
		require.Positive(t, report.Markers)
	}
	require.Equal(t, count, removed)
	require.Equal(t, count/perPack, emptied)
	db, err = pebbledb.Open(path, &pebbledb.Options{ReadOnly: true})
	require.NoError(t, err)
	iter, err := db.NewIter(nil)
	require.NoError(t, err)
	require.False(t, iter.First())
	require.NoError(t, iter.Error())
	require.NoError(t, iter.Close())
	require.NoError(t, db.Close())
}

func TestDropStoreMarkersPackByteBudget(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	batch := db.NewBatch()
	const count = 1100
	remaining := make([][]byte, 0, maxShardsPerObject-1)
	for i := range maxShardsPerObject - 1 {
		hash := make([]byte, sha256.Size)
		binary.BigEndian.PutUint32(hash, uint32(count+i))
		remaining = append(remaining, hash)
	}
	for i := range count {
		hash := make([]byte, sha256.Size)
		binary.BigEndian.PutUint32(hash, uint32(i))
		var pack [packIDSize]byte
		binary.BigEndian.PutUint32(pack[:], uint32(i))
		require.NoError(t, batch.Set(shardKey(Commitment{1}, hash), encodePackedShardMarker(10, 0, pack), nil))
		require.NoError(t, batch.Set(pruneKey(now.Add(-time.Minute), Commitment{1}, hash), nil, nil))
		require.NoError(t, batch.Set(promiseKey(hash), []byte{1}, nil))
		require.NoError(t, batch.Set(packMetaKey(pack), encodePackMembers(append([][]byte{hash}, remaining...)), nil))
	}
	require.NoError(t, batch.Commit(pebbledb.Sync))
	require.NoError(t, batch.Close())
	require.NoError(t, db.Close())
	opts := DropMarkersOptions{Backend: "packed"}
	preview, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Positive(t, preview.Markers)
	require.Less(t, preview.Markers, count)
	require.True(t, preview.Limited)
	opts.Apply = true
	first, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, preview, first)
	second, err := DropStoreMarkers(t.Context(), path, opts, now)
	require.NoError(t, err)
	require.Equal(t, count, first.Markers+second.Markers)
	require.False(t, second.Limited)
	db, err = pebbledb.Open(path, &pebbledb.Options{ReadOnly: true})
	require.NoError(t, err)
	for i := range count {
		var pack [packIDSize]byte
		binary.BigEndian.PutUint32(pack[:], uint32(i))
		data, err := getDropValue(db, packMetaKey(pack), 4+maxShardsPerObject*packedMemberSize)
		require.NoError(t, err)
		members, err := decodePackMembers(data)
		require.NoError(t, err)
		require.Equal(t, remaining, members)
	}
	require.NoError(t, db.Close())
}

func TestDropStoreMarkersSkippedWindowCountsOnce(t *testing.T) {
	path := t.TempDir()
	db, err := pebbledb.Open(path, &pebbledb.Options{})
	require.NoError(t, err)
	c := Commitment{1}
	shared := bytes.Repeat([]byte{1}, sha256.Size)
	good := bytes.Repeat([]byte{2}, sha256.Size)
	first := shardKey(c, shared)
	require.NoError(t, db.Set(first, []byte{1}, nil))
	require.NoError(t, db.Set(append(bytes.Clone(first), 'z'), []byte{1}, nil))
	require.NoError(t, db.Set(shardKey(c, good), []byte{1}, nil))
	require.NoError(t, db.Set(shardKey(Commitment{2}, shared), nil, nil))
	require.NoError(t, db.Close())
	report, err := DropStoreMarkers(t.Context(), path, DropMarkersOptions{Backend: "invalid", Apply: true, Limit: 1}, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, report.Markers)
	require.Equal(t, 1, report.Skipped["invalid shard key"])
}
