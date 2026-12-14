package readiness

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/celestiaorg/celestia-app/v13/fibre"
	fibregrpc "github.com/celestiaorg/celestia-app/v13/fibre/internal/grpc"
	"github.com/celestiaorg/celestia-app/v13/fibre/state"
	"github.com/celestiaorg/celestia-app/v13/pkg/rsema1d/rlc"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/celestiaorg/go-square/v4/share"
	core "github.com/cometbft/cometbft/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	gogoproto "github.com/cosmos/gogoproto/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

const (
	connections = 16
	// readFixtures is the number of stored shards per blob size that reads
	// rotate over. On a local store a reader holds one exclusively, so that
	// nobody refills the page cache it just emptied.
	readFixtures = 64
	syncPause    = 100 * time.Millisecond

	objectBackend = "object"
)

type storeBench struct {
	w        workload
	dir      string
	object   bool // the store is the validator's bucket, not its disk
	out      io.Writer
	server   *fibre.Server
	conns    []*grpc.ClientConn
	payer    *secp256k1.PrivKey
	seq      atomic.Uint64
	nextConn atomic.Uint64
	targets  []*target
}

type target struct {
	load
	id         fibre.BlobID
	uploadSize uint32
	shard      *types.BlobShard
	fixtures   chan fixture
}

type fixture struct {
	id   fibre.BlobID
	path string
}

type storeResult struct {
	Target     float64 `json:"target_bytes_per_second"`
	Result     float64 `json:"result_bytes_per_second"`
	ReadTarget float64 `json:"read_target_bytes_per_second"`
	ReadResult float64 `json:"read_bytes_per_second"`
	Uploads    int64   `json:"uploads"`
	UploadsOK  int64   `json:"uploads_ok"`
	Reads      int64   `json:"reads"`
	ReadsOK    int64   `json:"reads_ok"`
	Seconds    float64 `json:"seconds"`
	Aborted    bool    `json:"aborted,omitempty"`
	FirstError string  `json:"first_error,omitempty"`
	NoVerdict  string  `json:"no_verdict,omitempty"` // why ok means nothing
	OK         bool    `json:"ok"`
}

func newStoreBench(ctx context.Context, cfg fibre.ServerConfig, w workload, out io.Writer) (_ *storeBench, err error) {
	b := &storeBench{
		w:      w,
		out:    out,
		object: cfg.StorageBackend == objectBackend,
		payer:  secp256k1.GenPrivKey(),
	}
	if b.dir, err = os.MkdirTemp(cfg.Path, "readiness-bench-"); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, errors.Join(b.close()))
		}
	}()

	cfg.Path = b.dir
	cfg.ServerListenAddress = "127.0.0.1:0"
	cfg.ForceTLS = false
	// A few connections carry what many clients would.
	cfg.MaxConcurrentStreams = 1 << 16
	// The budget is a governance parameter, not a property of this host.
	cfg.UnlimitedBudget = true
	cfg.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	cfg.StateClientFn = func() (state.Client, error) {
		return benchChain{set: w.set}, nil
	}
	cfg.SignerFn = func(string) (core.PrivValidator, error) { return w.signer, nil }
	if b.server, err = fibre.NewServer(cfg); err != nil {
		return nil, err
	}
	if err := b.server.Start(ctx); err != nil {
		return nil, err
	}
	if b.object {
		fmt.Fprintf(out, "Store: S3, bucket %s under %s\n\n", cfg.ObjectStorage.Bucket, b.runPrefix())
	} else {
		fmt.Fprintf(out, "Store: local, in %s\n\n", b.dir)
	}

	for i := range connections {
		dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: sourceIP(i)}}
		conn, err := grpc.NewClient(b.server.ListenAddress(),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithWriteBufferSize(256<<10), // as fibre clients use
			grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
				return dialer.DialContext(ctx, "tcp", addr)
			}),
			grpc.WithDefaultCallOptions(
				grpc.MaxCallRecvMsgSize(cfg.MaxMessageSize),
				grpc.MaxCallSendMsgSize(cfg.MaxMessageSize),
				grpc.CallContentSubtype("fibre-proto"), // sends shard rows without copying them
			),
		)
		if err != nil {
			return nil, err
		}
		b.conns = append(b.conns, conn)
	}

	for _, l := range w.loads {
		t, err := b.newTarget(ctx, l)
		if err != nil {
			return nil, err
		}
		b.targets = append(b.targets, t)
	}
	return b, b.sync()
}

// sync is a no-op on S3: an upload returns only after its PUT completed.
func (b *storeBench) sync() error {
	if b.object {
		return nil
	}
	return syncfs(b.dir)
}

func (b *storeBench) runPrefix() string {
	o := b.server.Config.ObjectStorage
	return path.Join(o.Prefix, o.ChainID, o.ValidatorAddress)
}

// deleteObjects sweeps the run's prefix, which also takes the objects whose
// PUT was cancelled but still landed, unindexed.
func (b *storeBench) deleteObjects() error {
	o := b.server.Config.ObjectStorage
	fmt.Fprintf(b.out, "Deleting bench objects from bucket %s under %s; do not interrupt.\n", o.Bucket, b.runPrefix())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	awsCfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(o.Region))
	if err == nil {
		client := s3.NewFromConfig(awsCfg, func(opts *s3.Options) { opts.BaseEndpoint = aws.String(o.Endpoint) })
		err = sweep(ctx, client, o.Bucket, b.runPrefix()+"/", 5*time.Second)
	}
	if err != nil {
		return fmt.Errorf("bench objects are left in bucket %s under %s: %w", o.Bucket, b.runPrefix(), err)
	}
	return nil
}

type bucketClient interface {
	s3.ListObjectsV2APIClient
	DeleteObjects(context.Context, *s3.DeleteObjectsInput, ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

// sweep deletes the first batch under prefix until a listing a pause after
// the last deletion is empty: a PUT can land a little after its cancel.
func sweep(ctx context.Context, c bucketClient, bucket, prefix string, pause time.Duration) error {
	for empty := false; ; {
		page, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix})
		if err != nil {
			return fmt.Errorf("listing objects, which needs s3:ListBucket: %w", err)
		}
		if len(page.Contents) == 0 {
			if empty {
				return nil
			}
			empty = true
			time.Sleep(pause)
			continue
		}
		empty = false
		objects := make([]s3types.ObjectIdentifier, len(page.Contents))
		for i, o := range page.Contents {
			objects[i].Key = o.Key
		}
		out, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{
			Bucket: &bucket,
			Delete: &s3types.Delete{Objects: objects, Quiet: aws.Bool(true)},
		})
		if err == nil && len(out.Errors) > 0 {
			err = fmt.Errorf("%s: %s", aws.ToString(out.Errors[0].Key), aws.ToString(out.Errors[0].Message))
		}
		if err != nil {
			return fmt.Errorf("deleting objects: %w", err)
		}
	}
}

// close returns what failed to shut down, and the bench data it could not
// delete.
func (b *storeBench) close() (shutdown, leftover error) {
	for _, conn := range b.conns {
		shutdown = errors.Join(shutdown, conn.Close())
	}
	if b.server != nil {
		// Uploads still blocked on a stalled disk must not hold up the exit.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		shutdown = errors.Join(shutdown, b.server.Stop(ctx))
		cancel()
	}
	if b.object && b.server != nil && b.server.Store() != nil {
		leftover = b.deleteObjects()
	}
	if err := os.RemoveAll(b.dir); err != nil {
		leftover = errors.Join(leftover, fmt.Errorf("bench data is left in %s: %w", b.dir, err))
	}
	return shutdown, leftover
}

func (b *storeBench) newTarget(ctx context.Context, l load) (*target, error) {
	cfg, p := fibre.DefaultBlobConfigV0(), fibre.DefaultProtocolParams
	// blobSize includes the blob header.
	data := make([]byte, l.blobSize-(p.MaxBlobSize-cfg.MaxDataSize))
	_, _ = rand.Read(data)
	blob, err := fibre.NewBlob(data, cfg)
	if err != nil {
		return nil, err
	}
	defer blob.Free()

	t := &target{
		load:       l,
		id:         blob.ID(),
		uploadSize: uint32(blob.UploadSize()),
		shard:      &types.BlobShard{Rlcs: rlc.Marshal(blob.RLC())},
		fixtures:   make(chan fixture, readFixtures),
	}
	rows := b.w.set.Assign(t.id.Commitment(), cfg.TotalRows(), cfg.OriginalRows, p.MinRowsPerValidator(), p.LivenessThreshold)[b.w.val]
	err = blob.RowProofs(rows, func(index int, row []byte, proof [][]byte) {
		// row and proof alias blob storage, which is freed on return.
		src := &types.BlobRow{Index: uint32(index), Data: row, Proof: proof}
		t.shard.Rows = append(t.shard.Rows, gogoproto.Clone(src).(*types.BlobRow))
	})
	if err != nil {
		return nil, err
	}

	// The server does not verify what it serves, so the fixtures are the same
	// shard written straight to its store under random commitments.
	for range readFixtures {
		var commitment fibre.Commitment
		_, _ = rand.Read(commitment[:])
		id := fibre.NewBlobID(t.id.Version(), commitment)
		promise, err := b.promise(id, t.uploadSize)
		if err != nil {
			return nil, err
		}
		if err := b.server.Store().Put(ctx, promise, t.shard, time.Now().Add(types.DefaultShardRetention)); err != nil {
			return nil, fmt.Errorf("storing read fixture: %w", err)
		}
		f := fixture{id: id}
		if !b.object {
			hash, err := promise.Hash()
			if err != nil {
				return nil, err
			}
			// Mirrors the local store backend's file layout.
			f.path = filepath.Join(b.dir, shardsDir, commitment.String()+"-"+hex.EncodeToString(hash))
		}
		t.fixtures <- f
	}
	return t, nil
}

func (b *storeBench) run(ctx context.Context) (storeResult, error) {
	w := b.w
	res := storeResult{Target: w.ingress(), ReadTarget: readRatio * w.ingress()}
	// The server keeps storing an upload its client gave up on, payload in
	// memory, so a run that can no longer pass is stopped before they pile up.
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	uploads, reads := tally{spare: w.spare(1)}, tally{spare: w.spare(readRatio)}
	var (
		mu       sync.Mutex
		stopped  time.Time
		firstErr error
	)
	record := func(t *tally, size int64, err error) {
		mu.Lock()
		defer mu.Unlock()
		// What ends after the stop was cancelled by it and says nothing.
		if !stopped.IsZero() {
			return
		}
		t.scheduled++
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if t.lost += size; t.lost > t.spare {
				stopped = time.Now()
				cancel()
			}
			return
		}
		t.ok++
		t.bytes += size
	}

	// The store never syncs, so a slow disk could hide behind the page cache
	// for the whole run. Syncing all the time leaves work for the final sync
	// only if the disk is slower than the load.
	stop, syncErr := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			if err := b.sync(); err != nil {
				syncErr <- err
				return
			}
			select {
			case <-stop:
				syncErr <- nil
				return
			case <-time.After(syncPause):
			}
		}
	}()

	start := time.Now()
	end := start.Add(w.duration)
	var pacers sync.WaitGroup
	for _, t := range b.targets {
		pacers.Go(func() {
			pace(ctx, t.perSecond, end, w.timeLimit, func(ctx context.Context) {
				record(&uploads, t.wireSize, b.upload(ctx, t))
			})
		})
		pacers.Go(func() {
			pace(ctx, readRatio*t.perSecond, end, w.timeLimit, func(ctx context.Context) {
				record(&reads, t.wireSize, b.read(ctx, t))
			})
		})
	}
	pacers.Wait()
	close(stop)
	var err error
	switch {
	case parent.Err() != nil:
		res.NoVerdict = "unfinished"
		res.Seconds = time.Since(start).Seconds()
	case !stopped.IsZero():
		res.Aborted = true
		res.Seconds = stopped.Sub(start).Seconds()
	default:
		// A stalled flush must not keep Ctrl-C from ending the run.
		flushed := make(chan error, 1)
		go func() {
			err := <-syncErr
			if err == nil {
				err = b.sync()
			}
			flushed <- err
		}()
		select {
		case err = <-flushed:
			res.Seconds = max(w.duration, time.Since(start)).Seconds()
		case <-parent.Done():
			res.NoVerdict = "unfinished"
			res.Seconds = time.Since(start).Seconds()
		}
	}
	res.Uploads, res.UploadsOK, res.Reads, res.ReadsOK = uploads.scheduled, uploads.ok, reads.scheduled, reads.ok
	res.Result = float64(uploads.bytes) / res.Seconds
	res.ReadResult = float64(reads.bytes) / res.Seconds
	if err != nil {
		res.FirstError = fmt.Sprintf("syncing store: %v", err)
	} else if firstErr != nil {
		res.FirstError = firstErr.Error()
	}
	res.OK = res.NoVerdict == "" && err == nil && !res.Aborted &&
		float64(res.UploadsOK) >= minSuccess*float64(res.Uploads) &&
		res.Result >= minSuccess*res.Target &&
		res.ReadResult >= minSuccess*res.ReadTarget
	return res, parent.Err()
}

// spare is how many of its scheduled bytes a run can lose and still pass.
func (w workload) spare(ratio float64) int64 {
	secs := w.duration.Seconds()
	var scheduled float64
	for _, l := range w.loads {
		scheduled += math.Ceil(ratio*l.perSecond*secs) * float64(l.wireSize)
	}
	return int64(scheduled - minSuccess*ratio*w.ingress()*secs)
}

type tally struct{ scheduled, ok, bytes, lost, spare int64 }

// pace is open-loop: every slot gets its own goroutine, so a slow server
// never lowers the offered rate, and its deadline counts from its scheduled
// time, not from when it got to run.
func pace(ctx context.Context, perSecond float64, end time.Time, limit time.Duration, op func(context.Context)) {
	var ops sync.WaitGroup
	defer ops.Wait()
	start := time.Now()
	for i := 0; ; i++ {
		at := start.Add(time.Duration(float64(i) / perSecond * float64(time.Second)))
		if !at.Before(end) {
			return
		}
		time.Sleep(time.Until(at))
		if ctx.Err() != nil {
			return
		}
		ops.Go(func() {
			ctx, cancel := context.WithDeadline(ctx, at.Add(limit))
			defer cancel()
			op(ctx)
		})
	}
}

func (b *storeBench) promise(id fibre.BlobID, uploadSize uint32) (*fibre.PaymentPromise, error) {
	promise := &fibre.PaymentPromise{
		ChainID: benchChainID,
		Height:  1,
		// A namespace per promise keeps them unique whatever the clock resolution.
		Namespace:         share.MustNewV0Namespace(binary.BigEndian.AppendUint64([]byte("rb"), b.seq.Add(1))),
		UploadSize:        uploadSize,
		BlobVersion:       uint32(id.Version()),
		Commitment:        id.Commitment(),
		CreationTimestamp: time.Now().UTC(),
		SignerKey:         b.payer.PubKey().(*secp256k1.PubKey),
	}
	signBytes, err := promise.SignBytes()
	if err != nil {
		return nil, err
	}
	promise.Signature, err = b.payer.Sign(signBytes)
	return promise, err
}

func (b *storeBench) upload(ctx context.Context, t *target) error {
	promise, err := b.promise(t.id, t.uploadSize)
	if err != nil {
		return err
	}
	promisePb, err := promise.ToProto()
	if err != nil {
		return err
	}
	req := &types.UploadShardRequest{Promise: promisePb, Shard: t.shard}
	_, err = b.client().UploadShard(ctx, req)
	return err
}

func (b *storeBench) read(ctx context.Context, t *target) error {
	var f fixture
	select {
	case f = <-t.fixtures:
	case <-ctx.Done():
		return ctx.Err()
	}
	// S3 has no page cache to empty, so its fixtures need no lease.
	if b.object {
		t.fixtures <- f
	} else {
		defer func() { t.fixtures <- f }()
		if err := evict(f.path); err != nil {
			return fmt.Errorf("dropping shard from page cache: %w", err)
		}
	}
	p := fibre.DefaultProtocolParams
	codec := fibregrpc.NewDownloadCodec(p.MaxRowsPerValidator(), p.MerkleProofDepth())
	defer codec.Release()
	_, err := b.client().DownloadShard(ctx, &types.DownloadShardRequest{BlobId: f.id}, grpc.ForceCodecV2(codec))
	return err
}

func (b *storeBench) client() types.FibreClient {
	return types.NewFibreClient(b.conns[b.nextConn.Add(1)%uint64(len(b.conns))])
}
