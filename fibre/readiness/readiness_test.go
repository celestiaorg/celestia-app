package readiness

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	square "github.com/celestiaorg/go-square/v4"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	core "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
)

const mib = 1 << 20

// The expected values are the table in the readiness design.
func TestNewWorkload(t *testing.T) {
	tests := []struct {
		stake        float64
		rows         int
		large, small float64 // MiB/s, each at the full write rate
	}{
		{0.0102, 148, 84, 164},
		{0.0494, 608, 340, 551},
		{0.1213, 1491, 832, 1294},
	}
	for _, tt := range tests {
		w, err := newWorkload(tt.stake, ed25519.KeyType)
		require.NoError(t, err)
		require.Equal(t, tt.rows, w.rows)
		require.InDelta(t, tt.large, 2*w.loads[0].ingress()/mib, 1)
		require.InDelta(t, tt.small, 2*w.loads[1].ingress()/mib, 1)
		require.InDelta(t, (tt.large+tt.small)/2, w.ingress()/mib, 1)
	}
}

// runLight runs the store bench with a light load, 1 MiB blobs at 20 a
// second for 2 seconds: the real one needs a validator-sized host.
func runLight(t *testing.T, timeLimit time.Duration, keyType string) storeResult {
	w, err := newWorkload(0.02, keyType)
	require.NoError(t, err)
	w.duration, w.timeLimit = 2*time.Second, timeLimit
	l := load{blobSize: mib, perSecond: 20}
	l.wireSize, l.diskSize = shardSizes(w.rows, mib)
	w.loads = []load{l}

	cfg := fibre.DefaultServerConfig()
	cfg.Path = t.TempDir()
	bench, err := newStoreBench(t.Context(), cfg, w, io.Discard)
	require.NoError(t, err)
	res, err := bench.run(t.Context())
	require.NoError(t, err)
	require.NoError(t, errors.Join(bench.close()))
	left, err := os.ReadDir(cfg.Path)
	require.NoError(t, err)
	require.Empty(t, left, "bench directory must be removed")
	return res
}

func TestStore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping TestStore in short mode")
	}
	for _, keyType := range []string{ed25519.KeyType, mldsa65.KeyType} {
		t.Run(keyType, func(t *testing.T) {
			res := runLight(t, 2*time.Second, keyType)
			require.Positive(t, res.UploadsOK, res.FirstError)
			require.Positive(t, res.ReadsOK, res.FirstError)
		})
	}
}

func TestStoreStopsEarly(t *testing.T) {
	res := runLight(t, time.Nanosecond, ed25519.KeyType)
	require.True(t, res.Aborted)
	require.Contains(t, res.FirstError, "deadline exceeded")
	require.False(t, res.OK)
	require.Less(t, res.Seconds, 1.0)
}

func TestConsensus(t *testing.T) {
	for _, keyType := range []string{ed25519.KeyType, mldsa65.KeyType} {
		t.Run(keyType, func(t *testing.T) {
			w, err := newWorkload(0.02, keyType)
			require.NoError(t, err)
			require.Equal(t, keyType, w.val.PubKey.Type())
			if keyType == ed25519.KeyType {
				require.Equal(t, appconsts.MaxPayForFibreMessages, w.pffsPerBlock)
			}
			b, err := newConsensusBench(t.Context(), 2, w)
			require.NoError(t, err)
			before := b.app.VerifiedSignatureCount()
			for _, block := range b.blocks {
				require.Len(t, block, w.pffsPerBlock)
				if len(block) < appconsts.MaxPayForFibreMessages {
					// Check the next transaction against both real limits, independently
					// of the size estimate used to generate the workload.
					builder, err := square.NewBuilder(appconsts.DefaultGovMaxSquareSize, appconsts.SubtreeRootThreshold)
					require.NoError(t, err)
					txs := make([]core.Tx, 0, len(block)+1)
					for _, tx := range block {
						require.True(t, builder.AppendTx(tx))
						txs = append(txs, tx)
					}
					maxBytes := core.MaxDataBytes(appconsts.BlockMaxBytes, 0, benchValidators)
					require.True(t, !builder.AppendTx(block[0]) || core.ComputeProtoSizeForTxs(append(txs, txs[0])) > maxBytes)
				}
				_, err := b.execute(block)
				require.NoError(t, err)
			}
			// Certificate, promise and tx signature of each tx are verified and cached once.
			require.Equal(t, before+2*3*w.pffsPerBlock, b.app.VerifiedSignatureCount())
		})
	}
}

func TestInvalidConsensusKey(t *testing.T) {
	_, err := RunWithConsensusKey(t.Context(), fibre.DefaultServerConfig(), 0.02, io.Discard, "bad")
	require.ErrorContains(t, err, "unsupported consensus key type")
}

// fakeBucket serves the listings in order and records what is deleted.
type fakeBucket struct {
	t        *testing.T
	listings [][]string
	deleted  []string
}

func (f *fakeBucket) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	require.Equal(f.t, "bucket", *in.Bucket)
	require.Equal(f.t, "p/run/", *in.Prefix)
	require.NotEmpty(f.t, f.listings, "listed again after two empty listings")
	out := &s3.ListObjectsV2Output{}
	for _, k := range f.listings[0] {
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(k)})
	}
	f.listings = f.listings[1:]
	return out, nil
}

func (f *fakeBucket) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	require.Equal(f.t, "bucket", *in.Bucket)
	for _, o := range in.Delete.Objects {
		f.deleted = append(f.deleted, *o.Key)
	}
	return &s3.DeleteObjectsOutput{}, nil
}

// A key that lands after the first empty listing, as a cancelled PUT can, is
// deleted too.
func TestSweep(t *testing.T) {
	f := &fakeBucket{t: t, listings: [][]string{{"p/run/a", "p/run/b"}, {"p/run/c"}, nil, {"p/run/late"}, nil, nil}}
	require.NoError(t, sweep(t.Context(), f, "bucket", "p/run/", 0))
	require.Empty(t, f.listings)
	require.Equal(t, []string{"p/run/a", "p/run/b", "p/run/c", "p/run/late"}, f.deleted)
}
