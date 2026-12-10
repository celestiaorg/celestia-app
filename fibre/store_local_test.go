package fibre

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/cockroachdb/pebble/v2/vfs"
	"github.com/stretchr/testify/require"
)

func TestLocalBackendPayloadLifecycle(t *testing.T) {
	backend, err := newLocalBackend("/store", vfs.NewMem())
	require.NoError(t, err)

	var commitment Commitment
	commitment[0] = 1
	promiseHash := []byte{2}
	shard := &types.BlobShard{Rows: []*types.BlobRow{{Index: 3, Data: []byte("data")}}}

	has, err := backend.Has(t.Context(), commitment, promiseHash)
	require.NoError(t, err)
	require.False(t, has)
	_, err = backend.Get(t.Context(), commitment, promiseHash)
	require.ErrorIs(t, err, ErrStoreNotFound)
	require.NoError(t, backend.Delete(t.Context(), commitment, promiseHash))

	err = backend.Put(t.Context(), commitment, promiseHash, shard)
	require.NoError(t, err)
	err = backend.Put(t.Context(), commitment, promiseHash, shard)
	require.NoError(t, err)

	got, err := backend.Get(t.Context(), commitment, promiseHash)
	require.NoError(t, err)
	require.Equal(t, shard, got)
	has, err = backend.Has(t.Context(), commitment, promiseHash)
	require.NoError(t, err)
	require.True(t, has)

	require.NoError(t, backend.Delete(t.Context(), commitment, promiseHash))
	has, err = backend.Has(t.Context(), commitment, promiseHash)
	require.NoError(t, err)
	require.False(t, has)
}

func TestLocalBackendPutHonoursCancellation(t *testing.T) {
	backend, err := newLocalBackend("/store", vfs.NewMem())
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = backend.Put(ctx, Commitment{}, []byte{1}, &types.BlobShard{})
	require.ErrorIs(t, err, context.Canceled)
	has, err := backend.Has(t.Context(), Commitment{}, []byte{1})
	require.NoError(t, err)
	require.False(t, has)
}

// A write blocked on a slow disk ignores its context, so writes past the count
// cap must wait for capacity and give up when their context ends, instead of
// piling up more blocked writes and their buffers.
func TestLocalBackendPutCapsStalledWrites(t *testing.T) {
	defer func(wait time.Duration) { shardWriteWait = wait }(shardWriteWait)
	shardWriteWait = time.Minute
	fs := &stallingFS{FS: vfs.NewMem(), stall: make(chan struct{})}
	unstall := sync.OnceFunc(func() { close(fs.stall) })
	t.Cleanup(unstall)
	backend, err := newLocalBackend("/store", fs)
	require.NoError(t, err)
	shard := &types.BlobShard{Rows: []*types.BlobRow{{Index: 0, Data: []byte("data")}}}

	stalled := make(chan error, maxConcurrentShardWrites)
	for i := range maxConcurrentShardWrites {
		go func() { stalled <- backend.Put(t.Context(), Commitment{byte(i)}, []byte{1}, shard) }()
	}
	require.Eventually(t, func() bool { return fs.writes.Load() == maxConcurrentShardWrites }, 5*time.Second, time.Millisecond)

	// Cancel the extra Put only once it is on the wait path (it has asked for
	// its context's Done channel), so it cannot return at the up-front ctx check.
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &doneWatchCtx{Context: cancelCtx, watched: make(chan struct{})}
	extra := make(chan error, 1)
	go func() { extra <- backend.Put(ctx, Commitment{0xff}, []byte{1}, shard) }()
	select {
	case <-ctx.watched:
	case <-time.After(5 * time.Second):
		t.Fatal("Put past the write cap never waited for write capacity")
	}
	cancel()
	err = recvWithin(t, extra, "Put past the write cap blocked in a stalled write instead of honouring its context")
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "waiting for shard write capacity")

	unstall()
	for range maxConcurrentShardWrites {
		require.NoError(t, recvWithin(t, stalled, "stalled Put did not finish"))
	}
}

// recvWithin returns the next error from ch, failing the test with msg if none
// arrives within 5s.
func recvWithin(t *testing.T, ch <-chan error, msg string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
		return nil
	}
}

// doneWatchCtx closes watched the first time Done is called.
type doneWatchCtx struct {
	context.Context
	watched chan struct{}
	once    sync.Once
}

func (c *doneWatchCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.watched) })
	return c.Context.Done()
}

// In-flight writes are capped by bytes too: with two max-size shards stalled,
// a small Put is shed once the wait times out, and one that waits long enough
// is admitted when the disk catches up.
func TestLocalBackendPutCapsInFlightWriteBytes(t *testing.T) {
	defer func(wait time.Duration) { shardWriteWait = wait }(shardWriteWait)
	shardWriteWait = 10 * time.Millisecond
	fs := &stallingFS{FS: vfs.NewMem(), stall: make(chan struct{})}
	unstall := sync.OnceFunc(func() { close(fs.stall) })
	t.Cleanup(unstall)
	backend, err := newLocalBackend("/store", fs)
	require.NoError(t, err)

	// Rows share one buffer, so the shard is large on the wire but not in memory.
	row := make([]byte, 1<<20)
	large := &types.BlobShard{}
	for i := range maxPlausibleShardSize >> 20 {
		large.Rows = append(large.Rows, &types.BlobRow{Index: uint32(i), Data: row})
	}
	stalled := make(chan error, 2)
	for i := range 2 {
		go func() { stalled <- backend.Put(t.Context(), Commitment{byte(i)}, []byte{1}, large) }()
	}
	require.Eventually(t, func() bool { return fs.writes.Load() == 2 }, 5*time.Second, time.Millisecond)

	small := &types.BlobShard{Rows: []*types.BlobRow{{Index: 0, Data: []byte("data")}}}
	shed := make(chan error, 1)
	go func() { shed <- backend.Put(t.Context(), Commitment{2}, []byte{1}, small) }()
	err = recvWithin(t, shed, "Put was admitted past the byte cap into a stalled write")
	require.ErrorIs(t, err, errShardWritesBusy)

	shardWriteWait = time.Minute
	waiting := make(chan error, 1)
	go func() { waiting <- backend.Put(t.Context(), Commitment{3}, []byte{1}, small) }()
	// TryAcquire fails while the Put is queued on the semaphore; the two large
	// shards leave a few spare bytes, so it succeeds before then.
	require.Eventually(t, func() bool {
		if backend.writes.TryAcquire(1) {
			backend.writes.Release(1)
			return false
		}
		return true
	}, 5*time.Second, time.Millisecond)
	unstall()
	require.NoError(t, recvWithin(t, waiting, "waiting Put was not admitted"))
	for range 2 {
		require.NoError(t, recvWithin(t, stalled, "stalled Put did not finish"))
	}
}

// stallingFS blocks every file write until stall is closed, like a disk that
// cannot keep up, then discards the bytes.
type stallingFS struct {
	vfs.FS
	stall  chan struct{}
	writes atomic.Int64 // writes started
}

func (fs *stallingFS) Create(name string, category vfs.DiskWriteCategory) (vfs.File, error) {
	f, err := fs.FS.Create(name, category)
	if err != nil {
		return nil, err
	}
	return &stallingFile{File: f, fs: fs}, nil
}

type stallingFile struct {
	vfs.File
	fs *stallingFS
}

func (f *stallingFile) Write(p []byte) (int, error) {
	f.fs.writes.Add(1)
	<-f.fs.stall
	return len(p), nil
}
