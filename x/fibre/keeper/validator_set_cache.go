package keeper

import (
	"sync"

	errorsmod "cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/cometbft/cometbft/crypto"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/cometbft/cometbft/crypto/mldsa65"
	cmtmath "github.com/cometbft/cometbft/libs/math"
	core "github.com/cometbft/cometbft/types"
	sdked25519 "github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdkmldsa65 "github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/hashicorp/golang-lru/v2/simplelru"
)

// quorumFraction is the share of voting power a certificate must carry.
var quorumFraction = cmtmath.Fraction{Numerator: 2, Denominator: 3}

// certificateHistoricalHeight returns the staking historical info height holding the validator
// set that signs certificates for promiseHeight. Staking records historical info for height H in
// BeginBlock from the validators EndBlock(H-1) produced, and CometBFT only adopts those at H+1.
// The set that signs block H, which clients read through BlockAPI ValidatorSet(H), is therefore
// the one recorded at H-1. Staking's BeginBlocker runs before slashing and evidence, so a slash
// in block H-1 does not change the powers or order recorded there. The first block has no H-1;
// the genesis set signs it and is what staking records at that block.
func (k Keeper) certificateHistoricalHeight(ctx sdk.Context, promiseHeight int64) int64 {
	if promiseHeight == k.getGenesisHeight(ctx) {
		return promiseHeight
	}
	return promiseHeight - 1
}

// certificateValidatorSet returns the converted validator set a certificate at promiseHeight is
// checked against. A cached conversion still needs the height stored, but not decoded again.
func (k Keeper) certificateValidatorSet(ctx sdk.Context, promiseHeight int64) (*convertedValidatorSet, error) {
	height := k.certificateHistoricalHeight(ctx, promiseHeight)
	if k.valSetCache != nil {
		if cached, ok := k.valSetCache.Get(height); ok {
			if err := k.checkHistoricalInfo(ctx, height); err != nil {
				return nil, errorsmod.Wrapf(err, "failed to get historical validator set at height %d", height)
			}
			return cached, nil
		}
	}
	historicalInfo, err := k.stakingKeeper.GetHistoricalInfo(ctx, height)
	if err != nil {
		return nil, errorsmod.Wrapf(err, "failed to get historical validator set at height %d", height)
	}
	return k.validatorSetAtHeight(height, historicalInfo.Valset)
}

// checkSignatureSlots checks all positions before a quorum short-circuit can
// skip a trailing entry. Empty slots are abstentions.
func checkSignatureSlots(converted *convertedValidatorSet, signatures [][]byte) error {
	if len(signatures) > len(converted.validators) {
		return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "signature count %d exceeds validator count %d", len(signatures), len(converted.validators))
	}
	for i, sig := range signatures {
		if len(sig) == 0 {
			continue
		}
		if want := types.ValidatorSignatureSize(converted.validators[i].PubKey); len(sig) != want {
			return errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "invalid signature at index %d: expected %d bytes, got %d", i, want, len(sig))
		}
	}
	return nil
}

// validatorSetCacheSize is the number of heights whose converted validator set
// is kept. Payment promises reference recent heights; this is the v10 size (512)
// x3.25, scaled with the payment promise height window for 0.8s blocks.
const validatorSetCacheSize = 1664

// Bound both the hot key lookup and the parsed keys retained by historical
// sets. Each can hold two generations of up to 256 ML-DSA validators.
const mlDSAKeyCacheSize = 512

type validatorSetCache struct {
	keys *lru.Cache[string, mldsa65.PubKey]

	mu      sync.Mutex
	heights *simplelru.LRU[int64, *convertedValidatorSet]
	// Comet wraps a pointer. Count distinct parsed objects, including copies
	// of the same key parsed after eviction from the hot lookup.
	refs map[mldsa65.PubKey]int
}

func (c *validatorSetCache) Get(height int64) (*convertedValidatorSet, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heights.Get(height)
}

func (c *validatorSetCache) add(height int64, set *convertedValidatorSet) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Another conversion may have published this height while we parsed.
	if c.heights.Contains(height) {
		return
	}
	for _, v := range set.validators {
		if key, ok := v.PubKey.(mldsa65.PubKey); ok {
			c.refs[key]++
		}
	}
	c.heights.Add(height, set)
	for len(c.refs) > mlDSAKeyCacheSize {
		c.heights.RemoveOldest()
	}
}

// Called synchronously by the height LRU under mu.
func (c *validatorSetCache) release(_ int64, set *convertedValidatorSet) {
	for _, v := range set.validators {
		if key, ok := v.PubKey.(mldsa65.PubKey); ok {
			c.refs[key]--
			if c.refs[key] == 0 {
				delete(c.refs, key)
			}
		}
	}
}

// consensusKey shares only the parsed key. The validator's position and voting
// power always come from the historical set at the requested height.
func (c *validatorSetCache) consensusKey(key cryptotypes.PubKey) (crypto.PubKey, error) {
	if ed, ok := key.(*sdked25519.PubKey); ok {
		if len(ed.Key) != ed25519.PubKeySize {
			return nil, errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "invalid Ed25519 public key size %d", len(ed.Key))
		}
		return ed25519.PubKey(ed.Key), nil
	}
	ml, ok := key.(*sdkmldsa65.PubKey)
	if !ok {
		return nil, errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "unsupported consensus key type %T", key)
	}
	if c == nil {
		return mldsa65.NewPubKeyFromBytes(ml.Key)
	}
	if len(ml.Key) != mldsa65.PubKeySize {
		return nil, mldsa65.ErrInvalidPubKeySize
	}
	packed := string(ml.Key)
	if cached, ok := c.keys.Get(packed); ok {
		return cached, nil
	}
	parsed, err := mldsa65.NewPubKeyFromBytes(ml.Key)
	if err != nil {
		return nil, err
	}
	if cached, ok, _ := c.keys.PeekOrAdd(packed, parsed); ok {
		return cached, nil
	}
	return parsed, nil
}

// convertedValidatorSet is a validator set built from staking historical info.
// It is immutable once cached, so concurrent readers are safe.
type convertedValidatorSet struct {
	// validators is in historical info order. Validator signatures are
	// positional over this slice.
	validators []*core.Validator
	set        *core.ValidatorSet
}

// validatorSetAtHeight converts valset for use in signature verification,
// reusing an earlier conversion of the same height. Staking writes historical
// info once per height and only ever deletes it, so a height identifies its
// validator set. The cache lives in memory, and rolling state back requires an
// offline command and therefore a restart, so it cannot serve a stale set.
func (k Keeper) validatorSetAtHeight(height int64, valset []stakingtypes.Validator) (*convertedValidatorSet, error) {
	if k.valSetCache != nil {
		if cached, ok := k.valSetCache.Get(height); ok {
			return cached, nil
		}
	}

	var mlKeys int
	validators := make([]*core.Validator, len(valset))
	for i, val := range valset {
		consPubKey, err := val.ConsPubKey()
		if err != nil {
			return nil, errorsmod.Wrapf(err, "failed to get consensus public key for validator %s", val.GetOperator())
		}

		pubKey, err := k.valSetCache.consensusKey(consPubKey)
		if err != nil {
			return nil, errorsmod.Wrapf(err, "invalid consensus public key for validator %s", val.GetOperator())
		}
		if _, ok := pubKey.(mldsa65.PubKey); ok {
			mlKeys++
		}
		validators[i] = core.NewValidator(pubKey, val.Tokens.Int64())
	}

	converted := &convertedValidatorSet{
		validators: validators,
		set:        core.NewValidatorSet(validators),
	}
	// TotalVotingPower is computed lazily and memoized on the set. Force it
	// before publishing so a shared entry is never written to again.
	converted.set.TotalVotingPower()

	// Oversized sets are still valid. Avoid flushing other heights for them.
	if k.valSetCache != nil && mlKeys <= mlDSAKeyCacheSize {
		k.valSetCache.add(height, converted)
	}
	return converted, nil
}

// newValidatorSetCache returns the per-height validator set cache.
func newValidatorSetCache() *validatorSetCache {
	c := &validatorSetCache{refs: make(map[mldsa65.PubKey]int)}
	cache, err := simplelru.NewLRU(validatorSetCacheSize, c.release)
	if err != nil {
		panic(err)
	}
	keys, err := lru.New[string, mldsa65.PubKey](mlDSAKeyCacheSize)
	if err != nil {
		panic(err)
	}
	c.heights = cache
	c.keys = keys
	return c
}
