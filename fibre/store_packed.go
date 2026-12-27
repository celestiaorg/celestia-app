package fibre

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	pebbledb "github.com/cockroachdb/pebble/v2"
	gogoproto "github.com/cosmos/gogoproto/proto"
)

const (
	// packMetaPrefix keys the per-object member set used to decide when a packed
	// object holds no more live shards and can be deleted.
	packMetaPrefix = "/pack/"
	// packsSubdir is the key segment under which packed objects are stored,
	// parallel to shardsSubdir for one-object-per-shard writes.
	packsSubdir = "packs"
	// maxPackedObjectBytes caps a single packed object; a batch flushes before
	// it would exceed this. Together with maxPackedShardBytes it bounds how long
	// one PUT, and so every shard waiting on it, can take.
	maxPackedObjectBytes int64 = 256 << 20
	// maxPackedShardBytes is the largest shard that is packed. Larger shards
	// gain little from packing and would let one upload slow a whole batch, so
	// they take the one-object-per-shard path.
	maxPackedShardBytes int64 = 4 << 20
	// packedMinThroughput is the slowest upload rate a packed PUT is allowed:
	// its timeout is the per-request timeout plus the time to send the object
	// at this rate, so a full object gets as long as a small one plus 32s.
	packedMinThroughput int64 = 8 << 20
	// packedFlushDelay bounds the extra latency packing adds: a partial batch
	// that never fills uploads after this long. It is an internal constant, not
	// a knob, so packing stays a single setting.
	packedFlushDelay = 250 * time.Millisecond
	// maxPackedPruneSpread bounds how far apart the prune times of the shards
	// in one packed object may be. The object and the occupancy of its members
	// stay until the last member expires, so this bounds how long a late member
	// can hold the storage budget of early ones.
	maxPackedPruneSpread = pruneInterval
)

var (
	errPackedClosed = errors.New("packed storage closed")
	// errPackedPut marks a failed packed PUT. Store.Put then stores each member
	// on its own, so one bad batch never fails the other uploads in it.
	errPackedPut = errors.New("putting packed object")
	// errUnpackedShard marks a shard that already has a non-packed marker.
	// Store.Put then writes it through the plain path, as it did before
	// packing, which restores a payload that has gone missing.
	errUnpackedShard = errors.New("shard has a non-packed marker")
)

// packedBackend batches several shards into one S3 PUT to stay under object
// request-rate limits. A batch flushes when it reaches shardsPerObject, when it
// would exceed the per-object byte cap, after packedFlushDelay, or on shutdown,
// so nothing waits for a full batch. The byte range of each shard lives in its
// own shard marker (tag 0x06); a small per-object member set tracks when the
// last shard expires so the object can be deleted.
//
// It also serves reads, deletes, and pruning for shards packed earlier even
// when packing is off, so turning it off (shards_per_object back to 1) never
// loses previously-packed shards.
type packedBackend struct {
	object *objectBackend
	db     *pebbledb.DB
	// shardsPerObject above 1 routes new writes through packing. Otherwise the
	// backend only reads, deletes, and prunes shards packed earlier.
	shardsPerObject int
	flushDelay      time.Duration

	mu     sync.Mutex // guards the pending batch below
	queue  []*packedRequest
	size   int64
	timer  *time.Timer
	gen    uint64 // identifies the current batch so a stale timer never fires
	closed bool
	wg     sync.WaitGroup
	// minPruneAt and maxPruneAt span the prune times of the queued shards.
	minPruneAt, maxPruneAt time.Time

	// deleteMu serializes member-set updates during pruning and guards expired.
	// It is separate from mu so a slow object DELETE never blocks new batches.
	deleteMu sync.Mutex
	// expired holds the members of each packed object that a prune pass found
	// expired, until the object is deleted. After a restart, the next prune
	// pass fills it again.
	expired map[[packIDSize]byte]map[string]struct{}
}

// packedRequest is one shard awaiting packing. The caller blocks on done and
// keeps the shard buffers alive until the upload has stopped reading them.
type packedRequest struct {
	commitment  Commitment
	promiseHash []byte
	ppData      []byte // marshaled payment promise proto
	pruneAt     time.Time
	reader      *shardReader
	offset      int64 // byte offset inside the packed object, set at flush
	done        chan struct{}
	err         error
	dispatched  bool
}

func newPackedBackend(object *objectBackend, db *pebbledb.DB, shardsPerObject int) *packedBackend {
	return &packedBackend{object: object, db: db, shardsPerObject: shardsPerObject, flushDelay: packedFlushDelay, expired: make(map[[packIDSize]byte]map[string]struct{})}
}

func packMetaKey(packID [packIDSize]byte) []byte {
	return []byte(packMetaPrefix + hex.EncodeToString(packID[:]))
}

// packObjectKey derives the S3 key of a packed object from its identity.
func (b *packedBackend) packObjectKey(packID [packIDSize]byte) string {
	return b.object.key(packsSubdir, hex.EncodeToString(packID[:]))
}

// enqueue adds a shard to the pending batch and blocks until its batch is
// uploaded and committed, or the context ends. It returns only once the shard
// is durably stored or the attempt has failed, so the caller's occupancy
// reservation always matches what is stored.
func (b *packedBackend) enqueue(ctx context.Context, promise *PaymentPromise, promiseHash []byte, shard *types.BlobShard, pruneAt time.Time) error {
	reader, err := newShardReader(shard)
	if err != nil {
		return fmt.Errorf("encoding shard object: %w", err)
	}
	ppData, err := marshalPromise(promise)
	if err != nil {
		return err
	}
	// Keep Put idempotent for a shard that is already packed, but store it
	// again if its packed object has gone missing (e.g. deleted by a bucket
	// lifecycle rule); upload then moves it out of the old object's member set.
	// Concurrent uploads of one shard never get here: the server serializes
	// them per promise hash and re-checks the store first.
	if stored, err := b.stored(ctx, shardKey(promise.Commitment, promiseHash)); err != nil || stored {
		return err
	}
	req := &packedRequest{
		commitment:  promise.Commitment,
		promiseHash: promiseHash,
		ppData:      ppData,
		pruneAt:     pruneAt,
		reader:      reader,
		done:        make(chan struct{}),
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return errPackedClosed
	}
	// Flush the pending batch first if this shard cannot fit the object cap or
	// would spread its prune times too far.
	if len(b.queue) > 0 && (b.size+reader.size > maxPackedObjectBytes || b.exceedsPruneSpreadLocked(pruneAt)) {
		b.flushLocked()
	}
	if len(b.queue) == 0 {
		b.minPruneAt, b.maxPruneAt = pruneAt, pruneAt
	} else {
		b.minPruneAt, b.maxPruneAt = minTime(b.minPruneAt, pruneAt), maxTime(b.maxPruneAt, pruneAt)
	}
	b.queue = append(b.queue, req)
	b.size += reader.size
	if len(b.queue) == 1 {
		b.armTimerLocked()
	}
	if len(b.queue) >= b.shardsPerObject {
		b.flushLocked()
	}
	b.mu.Unlock()

	select {
	case <-req.done:
		return req.err
	case <-ctx.Done():
		b.mu.Lock()
		if !req.dispatched {
			b.removeQueuedLocked(req, ctx.Err())
			b.mu.Unlock()
			return ctx.Err()
		}
		b.mu.Unlock()
		// A dispatched batch still reads the caller's buffers; wait for its PUT.
		<-req.done
		return req.err
	}
}

// stored reports whether the shard at key is already packed in an object that
// still exists. It returns errUnpackedShard for any other existing marker, so
// that shard is written through the plain path, which never trusts the marker.
func (b *packedBackend) stored(ctx context.Context, key []byte) (bool, error) {
	marker, closer, err := b.db.Get(key)
	if errors.Is(err, pebbledb.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	marker = slices.Clone(marker)
	_ = closer.Close()
	if tag, _, err := decodeShardMarkerBackend(marker); err != nil || tag != packedObjectBackendTag {
		return false, errUnpackedShard
	}
	return b.has(ctx, marker)
}

// exceedsPruneSpreadLocked reports whether adding a shard pruned at pruneAt
// would spread the batch's prune times beyond maxPackedPruneSpread.
func (b *packedBackend) exceedsPruneSpreadLocked(pruneAt time.Time) bool {
	return maxTime(b.maxPruneAt, pruneAt).Sub(minTime(b.minPruneAt, pruneAt)) > maxPackedPruneSpread
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// removeQueuedLocked drops a still-queued request, e.g. after its caller's
// context ended, so it is never uploaded or accounted.
func (b *packedBackend) removeQueuedLocked(req *packedRequest, err error) {
	for i, pending := range b.queue {
		if pending != req {
			continue
		}
		// slices.Delete zeroes the vacated tail slot so the request and its
		// caller buffers can be garbage collected.
		b.queue = slices.Delete(b.queue, i, i+1)
		b.size -= req.reader.size
		if len(b.queue) == 0 && b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		req.err = err
		close(req.done)
		return
	}
}

// armTimerLocked schedules a flush of the current batch so a batch that never
// fills still uploads within flushDelay.
func (b *packedBackend) armTimerLocked() {
	b.gen++
	gen := b.gen
	b.timer = time.AfterFunc(b.flushDelay, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.gen == gen && len(b.queue) > 0 {
			b.flushLocked()
		}
	})
}

// flushLocked detaches the pending batch and uploads it off the lock.
func (b *packedBackend) flushLocked() {
	if len(b.queue) == 0 {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	requests := b.queue
	b.queue = nil
	b.size = 0
	for _, r := range requests {
		r.dispatched = true
	}
	b.wg.Go(func() {
		err := b.upload(requests)
		for _, r := range requests {
			r.err = err
			close(r.done)
		}
	})
}

// upload writes the batch as one S3 object, then commits every member's
// promise, shard marker, and prune index together with the object's member set
// in a single durable Pebble batch. The commit follows the PUT, so a crash
// between them can leave the object unreferenced (never read, a bounded storage
// leak) but never acknowledges a shard that is not durably recorded.
func (b *packedBackend) upload(requests []*packedRequest) error {
	var packID [packIDSize]byte
	if _, err := rand.Read(packID[:]); err != nil {
		return err
	}
	body := &shardReader{}
	for _, r := range requests {
		r.offset = body.size
		body.parts = append(body.parts, r.reader.parts...)
		body.size += r.reader.size
	}

	ctx, cancel := context.WithTimeout(context.Background(), packedUploadTimeout(b.object.requestTimeout, body.size))
	defer cancel()
	if m := b.object.metrics; m != nil {
		m.packedShards.Record(ctx, int64(len(requests)))
	}
	_, err := b.object.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(b.object.namespace.Bucket),
		Key:           aws.String(b.packObjectKey(packID)),
		Body:          body,
		ContentLength: aws.Int64(body.size),
	}, objectPutOptions)
	if err != nil {
		return fmt.Errorf("%w: %w", errPackedPut, err)
	}

	// deleteMu serializes this read-modify-write of older objects' member sets
	// with pruning.
	b.deleteMu.Lock()
	defer b.deleteMu.Unlock()
	batch := b.db.NewBatch()
	defer batch.Close()
	members := make([][]byte, len(requests))
	moved := map[[packIDSize]byte][][]byte{} // older object -> members leaving it
	for i, r := range requests {
		key := shardKey(r.commitment, r.promiseHash)
		if old, closer, err := b.db.Get(key); err == nil {
			if oldID, _, _, err := decodePackedShardMarker(old); err == nil {
				moved[oldID] = append(moved[oldID], r.promiseHash)
			}
			_ = closer.Close()
		} else if !errors.Is(err, pebbledb.ErrNotFound) {
			return err
		}
		marker := encodePackedShardMarker(r.reader.size, r.offset, packID)
		if err := setShardMeta(batch, r.commitment, r.promiseHash, r.ppData, marker, r.pruneAt); err != nil {
			return err
		}
		members[i] = r.promiseHash
	}
	if err := batch.Set(packMetaKey(packID), encodePackMembers(members), pebbledb.NoSync); err != nil {
		return err
	}
	var emptied [][packIDSize]byte
	for oldID, hashes := range moved {
		empty, err := b.removeMembers(batch, oldID, hashes)
		if err != nil {
			return err
		}
		if empty {
			emptied = append(emptied, oldID)
		}
	}
	if err := batch.Commit(pebbledb.Sync); err != nil {
		return err
	}
	// A re-stored shard's old object is normally gone already; delete it in
	// case it is not. A failure here only leaks the object, never a shard.
	for _, oldID := range emptied {
		delete(b.expired, oldID)
		_ = b.deleteObject(context.Background(), oldID)
	}
	return nil
}

// packedUploadTimeout gives a packed PUT the per-request timeout plus the time
// to send size bytes at packedMinThroughput.
func packedUploadTimeout(requestTimeout time.Duration, size int64) time.Duration {
	return requestTimeout + time.Duration(size)*time.Second/time.Duration(packedMinThroughput)
}

// has reports whether the packed object holding marker's shard still exists.
func (b *packedBackend) has(ctx context.Context, marker []byte) (bool, error) {
	packID, _, _, err := decodePackedShardMarker(marker)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, b.object.requestTimeout)
	defer cancel()
	_, err = b.object.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(b.object.namespace.Bucket),
		Key:    aws.String(b.packObjectKey(packID)),
	})
	switch {
	case isObjectNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("checking packed object: %w", err)
	default:
		return true, nil
	}
}

// removeMembers drops hashes from packID's member set in batch and reports
// whether the set is now empty, in which case it deletes the set too. The
// caller holds deleteMu.
func (b *packedBackend) removeMembers(batch *pebbledb.Batch, packID [packIDSize]byte, hashes [][]byte) (bool, error) {
	metaData, closer, err := b.db.Get(packMetaKey(packID))
	if errors.Is(err, pebbledb.ErrNotFound) {
		return false, nil // the object was already fully deleted
	}
	if err != nil {
		return false, err
	}
	// Pebble owns metaData until the closer closes; clone it so the member
	// slices stay valid while we rewrite them.
	metaData = slices.Clone(metaData)
	_ = closer.Close()
	members, err := decodePackMembers(metaData)
	if err != nil {
		return false, err
	}
	members = slices.DeleteFunc(members, func(h []byte) bool {
		return slices.ContainsFunc(hashes, func(x []byte) bool { return string(x) == string(h) })
	})
	if len(members) > 0 {
		return false, batch.Set(packMetaKey(packID), encodePackMembers(members), pebbledb.NoSync)
	}
	return true, batch.Delete(packMetaKey(packID), pebbledb.NoSync)
}

func (b *packedBackend) deleteObject(ctx context.Context, packID [packIDSize]byte) error {
	ctx, cancel := context.WithTimeout(ctx, b.object.requestTimeout)
	defer cancel()
	_, err := b.object.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(b.object.namespace.Bucket),
		Key:    aws.String(b.packObjectKey(packID)),
	})
	if err != nil && !isObjectNotFound(err) {
		return fmt.Errorf("deleting packed object: %w", err)
	}
	return nil
}

// get reads the shard that marker locates with a ranged GET of its object.
func (b *packedBackend) get(ctx context.Context, marker []byte) (*types.BlobShard, error) {
	packID, offset, size, err := decodePackedShardMarker(marker)
	if err != nil {
		return nil, err
	}
	rng := fmt.Sprintf("bytes=%d-%d", offset, offset+size-1)
	return b.object.getShard(ctx, b.packObjectKey(packID), &rng, size)
}

// deleteExpired records that the shards at indices have expired and deletes each
// object whose members have all expired. It returns the indices of the shards
// that are gone. The shards of an object that still has a live member, or whose
// DELETE failed, keep their markers and with them their occupancy, so the
// occupancy never drops below the bytes in the bucket; the next prune pass
// retries them. It leaves the markers of deleted shards for the caller (pruning)
// to delete, and is idempotent, so a retry after a crash is safe.
func (b *packedBackend) deleteExpired(ctx context.Context, shards []markedShard, indices []int) (deleted []int, err error) {
	var packIDs [][packIDSize]byte
	byPack := make(map[[packIDSize]byte][]int)
	b.deleteMu.Lock()
	for _, i := range indices {
		packID, _, _, decodeErr := decodePackedShardMarker(shards[i].marker)
		if decodeErr != nil {
			err = cmp.Or(err, decodeErr)
			continue
		}
		if byPack[packID] == nil {
			packIDs = append(packIDs, packID)
		}
		byPack[packID] = append(byPack[packID], i)
		if b.expired[packID] == nil {
			b.expired[packID] = make(map[string]struct{})
		}
		b.expired[packID][string(shards[i].id.promiseHash)] = struct{}{}
	}
	b.deleteMu.Unlock()
	for _, packID := range packIDs {
		if ctx.Err() != nil {
			return deleted, errors.Join(err, ctx.Err())
		}
		gone, deleteErr := b.deleteIfExpired(ctx, packID)
		if deleteErr != nil {
			err = cmp.Or(err, deleteErr)
			continue
		}
		if gone {
			deleted = append(deleted, byPack[packID]...)
		}
	}
	return deleted, err
}

// deleteIfExpired deletes a packed object and its member set if all members have
// expired or are stored elsewhere, and reports whether the object is gone. It
// holds deleteMu for one object only, so uploads can commit between deletions.
func (b *packedBackend) deleteIfExpired(ctx context.Context, packID [packIDSize]byte) (bool, error) {
	b.deleteMu.Lock()
	defer b.deleteMu.Unlock()
	metaData, closer, err := b.db.Get(packMetaKey(packID))
	if errors.Is(err, pebbledb.ErrNotFound) {
		delete(b.expired, packID)
		return true, nil // already deleted
	}
	if err != nil {
		return false, err
	}
	defer closer.Close()
	members, err := decodePackMembers(metaData)
	if err != nil {
		return false, err
	}
	for _, hash := range members {
		if _, ok := b.expired[packID][string(hash)]; ok {
			continue
		}
		if live, err := b.isMember(packID, hash); err != nil || live {
			return false, err
		}
	}
	// Delete the object before its member set, so a failed DELETE is retried at
	// the next prune instead of leaking the object.
	if err := b.deleteObject(ctx, packID); err != nil {
		return false, err
	}
	if err := b.db.Delete(packMetaKey(packID), pebbledb.Sync); err != nil {
		return false, err
	}
	delete(b.expired, packID)
	return true, nil
}

// isMember reports whether the current marker of a stored shard still points to
// packID. The plain write path replaces a marker without a change to the member set.
// A marker that cannot be decoded points to no object.
func (b *packedBackend) isMember(packID [packIDSize]byte, promiseHash []byte) (bool, error) {
	ppData, closer, err := b.db.Get(promiseKey(promiseHash))
	if errors.Is(err, pebbledb.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer closer.Close()
	var promise types.PaymentPromise
	if err := gogoproto.Unmarshal(ppData, &promise); err != nil {
		return false, fmt.Errorf("unmarshaling payment promise: %w", err)
	}
	var commitment Commitment
	if len(promise.Commitment) != len(commitment) {
		return false, fmt.Errorf("%w: stored commitment has %d bytes", ErrStoreIntegrity, len(promise.Commitment))
	}
	copy(commitment[:], promise.Commitment)
	marker, markerCloser, err := b.db.Get(shardKey(commitment, promiseHash))
	if errors.Is(err, pebbledb.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer markerCloser.Close()
	tag, _, err := decodeShardMarkerBackend(marker)
	if err != nil {
		return false, ignoreCorruptMarker(err)
	}
	if tag != packedObjectBackendTag {
		return false, nil
	}
	current, _, _, err := decodePackedShardMarker(marker)
	if err != nil {
		return false, ignoreCorruptMarker(err)
	}
	return current == packID, nil
}

// ignoreCorruptMarker drops the error of a marker that cannot be decoded.
// Nothing can read a shard through such a marker and pruning never expires it,
// so it must not keep its object. Pruning reports the marker itself.
func ignoreCorruptMarker(err error) error {
	if errors.Is(err, ErrStoreIntegrity) {
		return nil
	}
	return err
}

// Close flushes any partial batch, uploading it, and waits for every in-flight
// upload to finish before the Pebble database it indexes is closed.
func (b *packedBackend) Close() {
	b.mu.Lock()
	if !b.closed {
		b.closed = true
		b.flushLocked()
	}
	b.mu.Unlock()
	// Every caller waits: a second Close must not let the database close while
	// the first Close's uploads are still in flight.
	b.wg.Wait()
}

const packedMemberSize = 32 // sha256 promise hash

func encodePackMembers(hashes [][]byte) []byte {
	buf := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(hashes)*packedMemberSize), uint32(len(hashes)))
	for _, h := range hashes {
		buf = append(buf, h...)
	}
	return buf
}

func decodePackMembers(data []byte) ([][]byte, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("%w: pack member set too short", ErrStoreIntegrity)
	}
	count := int(binary.BigEndian.Uint32(data[:4]))
	if len(data) != 4+count*packedMemberSize {
		return nil, fmt.Errorf("%w: pack member set has %d bytes for %d members", ErrStoreIntegrity, len(data), count)
	}
	hashes := make([][]byte, count)
	for i := range count {
		start := 4 + i*packedMemberSize
		hashes[i] = data[start : start+packedMemberSize]
	}
	return hashes, nil
}
