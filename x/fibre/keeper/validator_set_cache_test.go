package keeper

import (
	"sync"
	"testing"

	"cosmossdk.io/math"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtmldsa65 "github.com/cometbft/cometbft/crypto/mldsa65"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	cryptocodec "github.com/cosmos/cosmos-sdk/crypto/codec"
	sdked25519 "github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// newStakingValidator builds the staking record validatorSetAtHeight converts,
// with the consensus key packed the way historical info carries it.
func newStakingValidator(t *testing.T, tokens int64) stakingtypes.Validator {
	t.Helper()

	privKey := ed25519.GenPrivKey()
	pubKey, err := cryptocodec.FromCmtPubKeyInterface(privKey.PubKey())
	require.NoError(t, err)
	anyPubKey, err := codectypes.NewAnyWithValue(pubKey)
	require.NoError(t, err)

	return stakingtypes.Validator{
		OperatorAddress: sdk.ValAddress(privKey.PubKey().Address()).String(),
		ConsensusPubkey: anyPubKey,
		Tokens:          math.NewInt(tokens),
	}
}

// TestValidatorSetAtHeightReusesConversion pins the memoization: a second read
// of the same height returns the entry the first one published rather than
// rebuilding it.
func TestValidatorSetAtHeightReusesConversion(t *testing.T) {
	k := Keeper{valSetCache: newValidatorSetCache()}
	valset := []stakingtypes.Validator{
		newStakingValidator(t, 1_000_000),
		newStakingValidator(t, 2_000_000),
	}

	first, err := k.validatorSetAtHeight(7, valset)
	require.NoError(t, err)
	second, err := k.validatorSetAtHeight(7, valset)
	require.NoError(t, err)

	require.Same(t, first, second)
}

// TestValidatorSetAtHeightKeysOnHeight pins that two heights do not share an
// entry: validator signatures are positional over the set, so serving one
// height's set for another would verify against the wrong keys.
func TestValidatorSetAtHeightKeysOnHeight(t *testing.T) {
	k := Keeper{valSetCache: newValidatorSetCache()}
	atSeven := []stakingtypes.Validator{newStakingValidator(t, 1_000_000)}
	atEight := []stakingtypes.Validator{newStakingValidator(t, 5_000_000)}

	seven, err := k.validatorSetAtHeight(7, atSeven)
	require.NoError(t, err)
	eight, err := k.validatorSetAtHeight(8, atEight)
	require.NoError(t, err)

	require.NotSame(t, seven, eight)
	require.Equal(t, int64(1_000_000), seven.set.TotalVotingPower())
	require.Equal(t, int64(5_000_000), eight.set.TotalVotingPower())
}

// TestValidatorSetAtHeightPreservesOrderAndPower pins what the conversion owes
// its callers: historical info order, because signatures are positional over
// it, and a total voting power already computed so a shared entry is never
// written to again.
func TestValidatorSetAtHeightPreservesOrderAndPower(t *testing.T) {
	k := Keeper{valSetCache: newValidatorSetCache()}
	valset := []stakingtypes.Validator{
		newStakingValidator(t, 1_000_000),
		newStakingValidator(t, 2_000_000),
		newStakingValidator(t, 3_000_000),
	}

	converted, err := k.validatorSetAtHeight(7, valset)
	require.NoError(t, err)

	require.Len(t, converted.validators, len(valset))
	for i, val := range valset {
		consPubKey, err := val.ConsPubKey()
		require.NoError(t, err)
		require.Equal(t, consPubKey.Bytes(), converted.validators[i].PubKey.Bytes())
		require.Equal(t, val.Tokens.Int64(), converted.validators[i].VotingPower)
	}
	require.Equal(t, int64(6_000_000), converted.set.TotalVotingPower())
}

func TestMLDSAValidatorSetCache(t *testing.T) {
	k := Keeper{valSetCache: newValidatorSetCache()}
	validator := newStakingValidator(t, 1_000_000)
	rotate := func() {
		priv, err := cmtmldsa65.GenPrivKey()
		require.NoError(t, err)
		pk, err := codectypes.NewAnyWithValue(&mldsa65.PubKey{Key: priv.PubKey().Bytes()})
		require.NoError(t, err)
		validator.ConsensusPubkey = pk
	}
	rotate()

	// Concurrent conversions must share a single parsed key but rebuild voting power.
	var wg sync.WaitGroup
	sets := make([]*convertedValidatorSet, 32)
	for i := range sets {
		wg.Go(func() {
			v := validator
			v.Tokens = math.NewInt(int64(i + 1))
			set, err := k.validatorSetAtHeight(int64(i+1), []stakingtypes.Validator{v})
			if err != nil {
				t.Error(err)
				return
			}
			sets[i] = set
		})
	}
	wg.Wait()
	require.Equal(t, len(sets), k.valSetCache.heights.Len())
	require.Equal(t, 1, k.valSetCache.keys.Len())
	require.NotNil(t, sets[0])
	key := sets[0].validators[0].PubKey
	for i, set := range sets {
		require.NotNil(t, set)
		// Comet's ML-DSA public key wraps a pointer to the parsed key.
		require.True(t, key == set.validators[0].PubKey)
		require.Equal(t, int64(i+1), set.set.TotalVotingPower())
	}

	rotate()
	next, err := k.validatorSetAtHeight(100, []stakingtypes.Validator{validator})
	require.NoError(t, err)
	require.False(t, key.Equals(next.validators[0].PubKey))
	require.Equal(t, 2, k.valSetCache.keys.Len())
}

func TestValidatorSetAtHeightRejectsMalformedKeys(t *testing.T) {
	for _, key := range []cryptotypes.PubKey{
		&sdked25519.PubKey{Key: make([]byte, ed25519.PubKeySize-1)},
		// A truncated ML-DSA key must never be interpreted as Ed25519.
		&mldsa65.PubKey{Key: make([]byte, ed25519.PubKeySize)},
	} {
		validator := newStakingValidator(t, 1_000_000)
		pk, err := codectypes.NewAnyWithValue(key)
		require.NoError(t, err)
		validator.ConsensusPubkey = pk
		k := Keeper{valSetCache: newValidatorSetCache()}
		_, err = k.validatorSetAtHeight(7, []stakingtypes.Validator{validator})
		require.ErrorContains(t, err, "invalid consensus public key")
		require.Zero(t, k.valSetCache.heights.Len())
	}
}

func TestValidatorSetAtHeightRejectsSecp256k1(t *testing.T) {
	pubKey, err := codectypes.NewAnyWithValue(secp256k1.GenPrivKey().PubKey())
	require.NoError(t, err)
	valset := []stakingtypes.Validator{{
		OperatorAddress: sdk.ValAddress(secp256k1.GenPrivKey().PubKey().Address()).String(),
		ConsensusPubkey: pubKey,
		Tokens:          math.NewInt(1_000_000),
	}}

	k := Keeper{valSetCache: newValidatorSetCache()}
	_, err = k.validatorSetAtHeight(7, valset)
	require.ErrorContains(t, err, "unsupported consensus key type")

	// A rejected set is not cached, so a later correct read is not poisoned.
	require.Zero(t, k.valSetCache.heights.Len())
}

// TestValidatorSetAtHeightWithoutCache pins that the cache is an optimization:
// a keeper built without one still converts, it just converts every time.
func TestValidatorSetAtHeightWithoutCache(t *testing.T) {
	k := Keeper{}
	valset := []stakingtypes.Validator{newStakingValidator(t, 1_000_000)}

	first, err := k.validatorSetAtHeight(7, valset)
	require.NoError(t, err)
	second, err := k.validatorSetAtHeight(7, valset)
	require.NoError(t, err)

	require.NotSame(t, first, second)
	require.Equal(t, first.set.TotalVotingPower(), second.set.TotalVotingPower())
}

// TestValidatorSetAtHeightEvicts pins that the cache is bounded: past its size
// the oldest height is dropped and rebuilt on the next read.
func TestValidatorSetAtHeightEvicts(t *testing.T) {
	k := Keeper{valSetCache: newValidatorSetCache()}
	valset := []stakingtypes.Validator{newStakingValidator(t, 1_000_000)}

	first, err := k.validatorSetAtHeight(1, valset)
	require.NoError(t, err)
	for height := int64(2); height <= validatorSetCacheSize+1; height++ {
		_, err = k.validatorSetAtHeight(height, valset)
		require.NoError(t, err)
	}
	require.Equal(t, validatorSetCacheSize, k.valSetCache.heights.Len())

	rebuilt, err := k.validatorSetAtHeight(1, valset)
	require.NoError(t, err)
	require.NotSame(t, first, rebuilt)
}

func TestMLDSAValidatorSetCacheKeyBudget(t *testing.T) {
	c := newValidatorSetCache()
	k := Keeper{valSetCache: c}
	vals := make([]stakingtypes.Validator, mlDSAKeyCacheSize+1)
	for i := range vals {
		priv, err := cmtmldsa65.GenPrivKey()
		require.NoError(t, err)
		pk, err := codectypes.NewAnyWithValue(&mldsa65.PubKey{Key: priv.PubKey().Bytes()})
		require.NoError(t, err)
		vals[i] = stakingtypes.Validator{ConsensusPubkey: pk, Tokens: math.NewInt(1)}
	}

	// Two heights share all keys. A concurrent duplicate publication must
	// not add an extra reference that survives eviction of both heights.
	for h := int64(1); h <= 2; h++ {
		set, err := k.validatorSetAtHeight(h, vals[:mlDSAKeyCacheSize])
		require.NoError(t, err)
		c.add(h, set)
	}
	require.Equal(t, 2, c.heights.Len())
	require.Len(t, c.refs, mlDSAKeyCacheSize)

	// Overflow in a single height must not invalidate the set or evict the cache.
	oversized, err := k.validatorSetAtHeight(3, vals)
	require.NoError(t, err)
	require.Len(t, oversized.validators, len(vals))
	require.Equal(t, 2, c.heights.Len())

	// A new generation evicts both old heights even though the old keys
	// may already have left the hot lookup.
	next, err := k.validatorSetAtHeight(4, vals[mlDSAKeyCacheSize:])
	require.NoError(t, err)
	require.Equal(t, 1, c.heights.Len())
	require.Len(t, c.refs, 1)
	cached, ok := c.Get(4)
	require.True(t, ok)
	require.Same(t, next, cached)
}
