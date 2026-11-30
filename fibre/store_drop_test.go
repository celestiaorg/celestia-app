package fibre

import (
	"bytes"
	"context"
	"crypto/sha256"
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
