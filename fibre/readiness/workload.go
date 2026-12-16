package readiness

import (
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/fibre/validator"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/go-square/v4/share"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	core "github.com/cometbft/cometbft/types"
)

type load struct {
	blobSize  int
	wireSize  int64 // bytes of the blob this validator receives
	diskSize  int64 // bytes of the shard file it stores
	perSecond float64
}

func (l load) ingress() float64 { return l.perSecond * float64(l.wireSize) }

type workload struct {
	duration  time.Duration
	timeLimit time.Duration // per upload or download, from its scheduled time
	rows      int
	loads     []load // the mix: half the write rate in the largest blobs, half in small ones

	keys         []crypto.PrivKey
	pffsPerBlock int
	signer       core.MockPV
	set          validator.Set
	val          *core.Validator
}

func (w workload) ingress() float64 {
	var sum float64
	for _, l := range w.loads {
		sum += l.ingress()
	}
	return sum
}

func (w workload) written() float64 {
	var sum float64
	for _, l := range w.loads {
		sum += l.perSecond * float64(l.diskSize)
	}
	return sum
}

func newWorkload(stake float64, keyType string) (workload, error) {
	p := fibre.DefaultProtocolParams
	w := workload{duration: time.Minute, timeLimit: 2 * time.Second, keys: make([]crypto.PrivKey, benchValidators)}
	for i := range w.keys {
		switch keyType {
		case ed25519.KeyType:
			w.keys[i] = ed25519.GenPrivKey()
		case mldsa65.KeyType:
			key, err := mldsa65.GenPrivKey()
			if err != nil {
				return workload{}, err
			}
			w.keys[i] = key
		default:
			return workload{}, fmt.Errorf("unsupported consensus key type %q", keyType)
		}
	}
	w.signer = core.NewMockPVWithParams(w.keys[0], false, false)
	w.set, w.val = benchSet(stake, w.keys)
	// The fixed PFF fixture needs less than 1 KiB for the signed transaction,
	// promise, slots and protobuf framing in addition to the quorum signatures.
	// Respect both PrepareProposal constraints when sizing both workloads.
	sigSize := ed25519.SignatureSize
	if keyType == mldsa65.KeyType {
		sigSize = mldsa65.SignatureSize
	}
	squareSize := min(appconsts.DefaultGovMaxSquareSize, appconsts.SquareSizeUpperBound)
	squareBytes := share.AvailableBytesFromCompactShares(squareSize * squareSize)
	blockBytes := core.MaxDataBytes(appconsts.BlockMaxBytes, 0, benchValidators)
	w.pffsPerBlock = min(appconsts.MaxPayForFibreMessages, min(int(blockBytes), squareBytes)/(1024+benchQuorum*sigSize))
	w.rows = w.set.AssignedRows(w.val, p.Rows, p.MinRowsPerValidator(), p.LivenessThreshold)

	half := func(blobSize int) load {
		l := load{blobSize: blobSize, perSecond: writeRate / 2 / float64(blobSize)}
		l.wireSize, l.diskSize = shardSizes(w.rows, blobSize)
		return l
	}
	// The small blobs are the smallest average that still reaches the write rate.
	pffsPerSecond := float64(w.pffsPerBlock) / blockInterval().Seconds()
	w.loads = []load{half(p.MaxBlobSize), half(int(writeRate / pffsPerSecond))}
	return w, nil
}

// benchBytes is what one run writes, with headroom for the store's metadata.
func (w workload) benchBytes() int64 {
	sum := w.written() * w.duration.Seconds()
	for _, l := range w.loads {
		sum += readFixtures * float64(l.diskSize)
	}
	return int64(1.1 * sum)
}

// shardSizes mirrors [fibre.ProtocolParams.MaxShardSize] and the framing of
// the store's shard file.
func shardSizes(rows, blobSize int) (wire, disk int64) {
	p := fibre.DefaultProtocolParams
	rowSize, depth, rlcs := p.RowSize(0, blobSize), p.MerkleProofDepth(), p.Rows*16
	wire = int64(rows*(4+rowSize+depth*sha256.Size) + rlcs)
	disk = int64(12 + rlcs + rows*(12+rowSize+depth*(4+sha256.Size)))
	return wire, disk
}

// benchSet returns a full validator set in which the signer holds the given
// share of the voting power.
func benchSet(stake float64, keys []crypto.PrivKey) (validator.Set, *core.Validator) {
	const total = 1_000_000_000
	others := len(keys) - 1
	own := max(int64(stake*total), 1)

	key := keys[0].PubKey()
	vals := make([]*core.Validator, others+1)
	vals[0] = core.NewValidator(key, own)
	for i := range others {
		vals[i+1] = core.NewValidator(keys[i+1].PubKey(), max((total-own)/int64(others), 1))
	}
	set := validator.Set{ValidatorSet: core.NewValidatorSet(vals), Height: 1}
	val, _ := set.GetByAddress(key.Address())
	return set, val
}
