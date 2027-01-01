package fibre

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	pebbledb "github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
)

// shardBackend stores shard payloads in one storage backend.
type shardBackend interface {
	backendTag() shardBackendTag
	Put(context.Context, Commitment, []byte, *types.BlobShard) error
	Get(context.Context, Commitment, []byte) (*types.BlobShard, error)
	Has(context.Context, Commitment, []byte) (bool, error)
	Delete(context.Context, Commitment, []byte) error
}

// routedStorage writes to its primary backend and routes existing markers by tag.
type routedStorage struct {
	primary   shardBackend
	secondary shardBackend
	// packed batches several shards into one object. It is non-nil only when
	// packing is enabled or previously-packed shards still need reads or pruning.
	packed *packedBackend
	// objectMarkersPresent and packedMarkersPresent are captured when the store
	// opens. They reflect the marker backend tag only; a packed marker with an
	// invalid offset still counts.
	objectMarkersPresent bool
	packedMarkersPresent bool
}

func newRoutedStorage(primary, secondary shardBackend) *routedStorage {
	return &routedStorage{primary: primary, secondary: secondary}
}

func openRoutedStorage(ctx context.Context, cfg StoreConfig, db *pebbledb.DB, filesystem vfs.FS) (*routedStorage, error) {
	local, err := newLocalBackend(cfg.Path, filesystem)
	if err != nil {
		return nil, fmt.Errorf("opening local shard storage: %w", err)
	}
	object, objectMarkersPresent, packedMarkersPresent, err := openObjectBackend(ctx, cfg, db)
	if err != nil {
		return nil, fmt.Errorf("opening object shard storage: %w", err)
	}
	var storage *routedStorage
	if cfg.StorageBackend == storageBackendObject {
		storage = newRoutedStorage(object, local)
	} else {
		storage = newRoutedStorage(local, object)
	}
	storage.objectMarkersPresent = objectMarkersPresent
	storage.packedMarkersPresent = packedMarkersPresent
	// Only object mode packs new shards. Shards packed earlier stay readable
	// and prunable in either mode.
	shardsPerObject := 1
	if cfg.StorageBackend == storageBackendObject {
		shardsPerObject = cfg.ObjectStorage.ShardsPerObject
	}
	if backend, ok := object.(*objectBackend); ok && (shardsPerObject > 1 || packedMarkersPresent) {
		storage.packed = newPackedBackend(backend, db, shardsPerObject)
	}
	return storage, nil
}

func (s *routedStorage) setMetrics(metrics *serverMetrics) {
	switch backend := s.primary.(type) {
	case *localBackend:
		backend.metrics = metrics
	case *objectBackend:
		backend.metrics = metrics
	}
	if s.packed != nil {
		// The packed backend may wrap the object backend in the secondary slot
		// (local mode with previously-packed shards), which the switch skips.
		s.packed.object.metrics = metrics
	}
}

func (s *routedStorage) marker(size int64) []byte {
	return encodeShardMarkerForBackend(s.primary.backendTag(), size)
}

func (s *routedStorage) Put(ctx context.Context, marker []byte, commitment Commitment, promiseHash []byte, shard *types.BlobShard) error {
	backend, err := s.backendForMarker(marker)
	if err != nil {
		return err
	}
	return backend.Put(ctx, commitment, promiseHash, shard)
}

func (s *routedStorage) Get(ctx context.Context, marker []byte, commitment Commitment, promiseHash []byte) (*types.BlobShard, error) {
	tag, size, err := decodeShardMarkerBackend(marker)
	if err != nil {
		return nil, err
	}
	if tag == packedObjectBackendTag && s.packed != nil {
		return s.packed.get(ctx, marker)
	}
	backend, err := s.backend(tag)
	if err != nil {
		return nil, err
	}
	if object, ok := backend.(*objectBackend); ok {
		return object.getShard(ctx, object.objectKey(commitment, promiseHash), nil, size)
	}
	return backend.Get(ctx, commitment, promiseHash)
}

func (s *routedStorage) Has(ctx context.Context, marker []byte, commitment Commitment, promiseHash []byte) (bool, error) {
	if s.isPacked(marker) {
		// Check the object, not just the marker, so a packed object deleted
		// out of band reads as missing and the shard is uploaded again.
		return s.packed.has(ctx, marker)
	}
	backend, err := s.backendForMarker(marker)
	if err != nil {
		return false, err
	}
	return backend.Has(ctx, commitment, promiseHash)
}

func (s *routedStorage) Delete(ctx context.Context, marker []byte, commitment Commitment, promiseHash []byte) error {
	backend, err := s.backendForMarker(marker)
	if err != nil {
		return err
	}
	return backend.Delete(ctx, commitment, promiseHash)
}

type markedShard struct {
	id     shardID
	marker []byte
}

// DeleteBatch deletes payloads by marker and returns their successful input positions.
// The caller keeps metadata for the others and retries them in a later prune pass. These
// are failed deletions and packed shards whose object still has a live shard.
// Object requests contain at most 1,000 keys.
func (s *routedStorage) DeleteBatch(ctx context.Context, shards []markedShard) ([]int, error) {
	var local, objects, packed []int
	var object *objectBackend
	for i, shard := range shards {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.isPacked(shard.marker) {
			packed = append(packed, i)
			continue
		}
		backend, err := s.backendForMarker(shard.marker)
		if err != nil {
			return nil, err
		}
		if backend.backendTag() == objectBackendTag {
			var ok bool
			object, ok = backend.(*objectBackend)
			if !ok {
				return nil, fmt.Errorf("%w: object backend does not support batch deletion", ErrStoreIntegrity)
			}
			objects = append(objects, i)
		} else {
			local = append(local, i)
		}
	}

	var successful []int
	var deleteErr error
	for _, i := range local {
		if err := ctx.Err(); err != nil {
			return successful, errors.Join(deleteErr, err)
		}
		shard := shards[i]
		if err := s.Delete(ctx, shard.marker, shard.id.commitment, shard.id.promiseHash); err != nil {
			if ctx.Err() != nil {
				return successful, errors.Join(deleteErr, err, ctx.Err())
			}
			if deleteErr == nil {
				deleteErr = err
			}
			continue
		}
		successful = append(successful, i)
	}
	if len(packed) > 0 {
		deleted, err := s.packed.deleteExpired(ctx, shards, packed)
		successful = append(successful, deleted...)
		if err != nil {
			if ctx.Err() != nil {
				return successful, errors.Join(deleteErr, err)
			}
			deleteErr = cmp.Or(deleteErr, err)
		}
	}
	for indices := range slices.Chunk(objects, maxObjectDeleteBatchSize) {
		ids := make([]shardID, len(indices))
		for i, index := range indices {
			ids[i] = shards[index].id
		}
		results, err := object.DeleteObjects(ctx, ids)
		if err != nil {
			if ctx.Err() != nil {
				return successful, errors.Join(deleteErr, err, ctx.Err())
			}
			deleteErr = errors.Join(deleteErr, err)
			continue
		}
		for i, err := range results {
			if err != nil {
				if deleteErr == nil {
					deleteErr = err
				}
				continue
			}
			successful = append(successful, indices[i])
		}
	}
	if deleteErr != nil {
		return successful, &partialDeleteError{err: deleteErr}
	}
	return successful, nil
}

// partialDeleteError reports payload failures after all deletions were attempted.
type partialDeleteError struct {
	err          error
	integrityErr error
}

func (e *partialDeleteError) Error() string { return e.Unwrap().Error() }
func (e *partialDeleteError) Unwrap() error { return errors.Join(e.err, e.integrityErr) }

func (s *routedStorage) size(marker []byte, commitment Commitment, promiseHash []byte) (int64, error) {
	tag, size, err := decodeShardMarkerBackend(marker)
	if err != nil {
		return 0, err
	}
	if !s.isPacked(marker) {
		if _, err := s.backend(tag); err != nil {
			return 0, err
		}
	}
	if size > 0 {
		return size, nil
	}
	local, err := s.localBackend()
	if err != nil {
		return 0, err
	}
	return local.size(commitment, promiseHash)
}

func (s *routedStorage) diskAvailable() (int64, error) {
	local, err := s.localBackend()
	if err != nil {
		return 0, err
	}
	return local.diskAvailable()
}

// resetStaging removes incomplete local writes, including writes left before a switch to object mode.
// Object backends do not use the local staging directory.
func (s *routedStorage) resetStaging() (int, error) {
	local, err := s.localBackend()
	if err != nil {
		return 0, err
	}
	return local.resetStaging()
}

func (s *routedStorage) backendForMarker(marker []byte) (shardBackend, error) {
	tag, _, err := decodeShardMarkerBackend(marker)
	if err != nil {
		return nil, err
	}
	return s.backend(tag)
}

// isPacked reports whether marker routes to the attached packed backend.
func (s *routedStorage) isPacked(marker []byte) bool {
	tag, _, err := decodeShardMarkerBackend(marker)
	return err == nil && tag == packedObjectBackendTag && s.packed != nil
}

func (s *routedStorage) backend(tag shardBackendTag) (shardBackend, error) {
	if s.primary.backendTag() == tag {
		return s.primary, nil
	}
	if s.secondary != nil && s.secondary.backendTag() == tag {
		return s.secondary, nil
	}
	return nil, fmt.Errorf("%w: shard backend 0x%02x is unavailable", ErrStoreIntegrity, tag)
}

func (s *routedStorage) localBackend() (*localBackend, error) {
	if local, ok := s.primary.(*localBackend); ok {
		return local, nil
	}
	if local, ok := s.secondary.(*localBackend); ok {
		return local, nil
	}
	return nil, fmt.Errorf("%w: local shard backend is unavailable", ErrStoreIntegrity)
}
