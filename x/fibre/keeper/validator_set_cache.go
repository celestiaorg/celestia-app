package keeper

import (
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
func checkSignatureSlots(ctx sdk.Context, converted *convertedValidatorSet, signatures [][]byte) error {
	if converted.hasMLDSA && ctx.ConsensusParams().Version.GetApp() < 13 {
		return errorsmod.Wrap(sdkerrors.ErrInvalidRequest, "ML-DSA certificates require app version 13")
	}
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

// A parsed ML-DSA-65 key retains about 39 KiB. Share immutable keys across
// heights, but also cap the heights retaining them in case every key rotates.
// At 100 validators, 16 heights and 256 cached keys retain at most ~71 MiB
// of parsed keys even if the two caches have no keys in common.
const (
	mlDSAHeightCacheSize = 16
	mlDSAKeyCacheSize    = 256
)

type validatorSetCache struct {
	*lru.Cache[int64, *convertedValidatorSet]
	keys *lru.Cache[string, mldsa65.PubKey]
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
	hasMLDSA   bool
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

	validators := make([]*core.Validator, len(valset))
	hasMLDSA := false
	for i, val := range valset {
		consPubKey, err := val.ConsPubKey()
		if err != nil {
			return nil, errorsmod.Wrapf(err, "failed to get consensus public key for validator %s", val.GetOperator())
		}

		// PQ-TEST: preserve the historical key type instead of requiring Ed25519.
		pubKey, err := k.valSetCache.consensusKey(consPubKey)
		if err != nil {
			return nil, errorsmod.Wrapf(err, "invalid consensus public key for validator %s", val.GetOperator())
		}
		hasMLDSA = hasMLDSA || pubKey.Type() == mldsa65.KeyType
		validators[i] = core.NewValidator(pubKey, val.Tokens.Int64())
	}

	converted := &convertedValidatorSet{
		hasMLDSA:   hasMLDSA,
		validators: validators,
		set:        core.NewValidatorSet(validators),
	}
	// TotalVotingPower is computed lazily and memoized on the set. Force it
	// before publishing so a shared entry is never written to again.
	converted.set.TotalVotingPower()

	if k.valSetCache != nil {
		if hasMLDSA {
			// Resize is synchronized. Once an ML-DSA set is seen the cache
			// stays small, even when older Ed25519 heights are requested.
			k.valSetCache.Resize(mlDSAHeightCacheSize)
		}
		k.valSetCache.Add(height, converted)
	}
	return converted, nil
}

// newValidatorSetCache returns the per-height validator set cache.
func newValidatorSetCache() *validatorSetCache {
	cache, err := lru.New[int64, *convertedValidatorSet](validatorSetCacheSize)
	if err != nil {
		panic(err)
	}
	keys, err := lru.New[string, mldsa65.PubKey](mlDSAKeyCacheSize)
	if err != nil {
		panic(err)
	}
	return &validatorSetCache{Cache: cache, keys: keys}
}
