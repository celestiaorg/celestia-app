package signal_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"sort"
	"testing"

	"cosmossdk.io/core/header"
	"cosmossdk.io/log"
	sdkmath "cosmossdk.io/math"
	"cosmossdk.io/store"
	"cosmossdk.io/store/metrics"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/x/signal"
	"github.com/celestiaorg/celestia-app/v13/x/signal/types"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	dbm "github.com/cosmos/cosmos-db"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVersionFromBytes ensures the helper is total over arbitrary inputs.
// `binary.BigEndian.Uint64` panics on inputs shorter than 8 bytes; the helper
// must guard against that to avoid panicking inside store-iteration paths.
func TestVersionFromBytes(t *testing.T) {
	tests := []struct {
		name  string
		input []byte
		want  uint64
	}{
		{"nil", nil, 0},
		{"empty", []byte{}, 0},
		{"one byte", []byte{0x01}, 0},
		{"seven bytes", []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}, 0},
		{"canonical 8 bytes", []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x07}, 7},
		{"nine bytes is rejected", []byte{0, 0, 0, 0, 0, 0, 0, 7, 0}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.NotPanics(t, func() {
				assert.Equal(t, tt.want, signal.VersionFromBytes(tt.input))
			})
		})
	}
}

func TestGetVotingPowerThreshold(t *testing.T) {
	bigInt := big.NewInt(0)
	bigInt.SetString("23058430092136939518", 10)

	type testCase struct {
		name       string
		validators map[string]int64
		want       sdkmath.Int
	}
	testCases := []testCase{
		{
			name:       "empty validators",
			validators: map[string]int64{},
			want:       sdkmath.NewInt(0),
		},
		{
			name:       "one validator with 6 power returns 5 because the threshold is 5/6",
			validators: map[string]int64{testutil.ValAddrs[0].String(): 6},
			want:       sdkmath.NewInt(5),
		},
		{
			name:       "one validator with 11 power (11 * 5/6 = 9.16666667) so should round up to 10",
			validators: map[string]int64{testutil.ValAddrs[0].String(): 11},
			want:       sdkmath.NewInt(10),
		},
		{
			name:       "one validator with voting power of math.MaxInt64",
			validators: map[string]int64{testutil.ValAddrs[0].String(): math.MaxInt64},
			want:       sdkmath.NewInt(7686143364045646506),
		},
		{
			// 5/6 of the total is 416666666666666669.17. An 18-digit decimal
			// 5/6 rounds this down to 416666666666666669.
			name:       "total power above 5e17 rounds up to the exact ceiling",
			validators: map[string]int64{testutil.ValAddrs[0].String(): 500_000_000_000_000_003},
			want:       sdkmath.NewInt(416666666666666670),
		},
		{
			name: "multiple validators with voting power of math.MaxInt64",
			validators: map[string]int64{
				testutil.ValAddrs[0].String(): math.MaxInt64,
				testutil.ValAddrs[1].String(): math.MaxInt64,
				testutil.ValAddrs[2].String(): math.MaxInt64,
			},
			want: sdkmath.NewIntFromBigInt(bigInt),
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			config := encoding.MakeConfig(app.ModuleEncodingRegisters...)
			stakingKeeper := newMockStakingKeeper(tc.validators)
			k := signal.NewKeeper(config.Codec, nil, stakingKeeper, headerVersionGetter{})
			got, err := k.GetVotingPowerThreshold(sdk.Context{})
			assert.NoError(t, err)
			assert.True(t, tc.want.Equal(got), fmt.Sprintf("want %v, got %v", tc.want.String(), got.String()))
		})
	}
}

func TestSignalVersion(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)
	t.Run("should return an error if the signal version is less than the current version", func(t *testing.T) {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: testutil.ValAddrs[0].String(),
			Version:          0,
		})
		assert.Error(t, err)
		assert.ErrorIs(t, err, types.ErrInvalidSignalVersion)
	})
	t.Run("should not return an error if the signal version is greater than the next version", func(t *testing.T) {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: testutil.ValAddrs[0].String(),
			Version:          3,
		})
		assert.NoError(t, err)
	})
	t.Run("should return an error if the validator was not found", func(t *testing.T) {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: testutil.ValAddrs[4].String(),
			Version:          2,
		})
		require.Error(t, err)
		require.ErrorIs(t, err, stakingtypes.ErrNoValidatorFound)
	})
	t.Run("should not return an error if the signal version and validator are valid", func(t *testing.T) {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: testutil.ValAddrs[0].String(),
			Version:          2,
		})
		require.NoError(t, err)

		res, err := upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
			Version: 2,
		})
		require.NoError(t, err)
		require.EqualValues(t, 40, res.VotingPower)
		require.EqualValues(t, 100, res.ThresholdPower)
		require.EqualValues(t, 120, res.TotalVotingPower)
	})
	t.Run("should emit custom event", func(t *testing.T) {
		upgradeKeeper, ctx, _ := setup(t)
		ctx = ctx.WithEventManager(sdk.NewEventManager())

		valAddr := testutil.ValAddrs[0].String()
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: valAddr,
			Version:          2,
		})
		require.NoError(t, err)

		events := ctx.EventManager().Events()
		require.Len(t, events, 1)

		event := events[0]
		require.Equal(t, types.EventTypeSignalVersion, event.Type)
		require.Len(t, event.Attributes, 2)

		var validatorAddress, actionAttribute sdk.Attribute
		for _, attr := range event.Attributes {
			switch attr.Key {
			case types.AttributeKeyValidatorAddress:
				validatorAddress = sdk.Attribute{Key: attr.Key, Value: attr.Value}
			case sdk.AttributeKeyAction:
				actionAttribute = sdk.Attribute{Key: attr.Key, Value: attr.Value}
			}
		}

		require.Equal(t, types.AttributeKeyValidatorAddress, validatorAddress.Key)
		require.Equal(t, valAddr, validatorAddress.Value)
		require.Equal(t, sdk.AttributeKeyAction, actionAttribute.Key)
		require.Equal(t, types.URLMsgSignalVersion, actionAttribute.Value)
	})
}

func TestSignalVersionRejectsUnbondedValidator(t *testing.T) {
	k, ctx, stakingKeeper := setup(t)
	unbonded := sdk.ValAddress(bytes.Repeat([]byte{0}, 20))
	stakingKeeper.unbonded[unbonded.String()] = struct{}{}

	_, err := k.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: unbonded.String(),
		Version:          2,
	})
	require.ErrorIs(t, err, types.ErrValidatorNotBonded)
}

// TestUnbondedValidatorCanReplaceItsSignal checks that a validator that left
// the bonded set can still replace the signal it stored while bonded, so an
// old signal is not counted again when it rejoins the set.
func TestUnbondedValidatorCanReplaceItsSignal(t *testing.T) {
	k, ctx, stakingKeeper := setup(t)
	val := testutil.ValAddrs[0]
	_, err := k.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: val.String(), Version: 2})
	require.NoError(t, err)

	// The validator leaves the bonded set.
	delete(stakingKeeper.validators, val.String())
	stakingKeeper.unbonded[val.String()] = struct{}{}

	_, err = k.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: val.String(), Version: 3})
	require.NoError(t, err)

	// It rejoins with its power: only the new signal counts.
	delete(stakingKeeper.unbonded, val.String())
	stakingKeeper.validators[val.String()] = 40
	res, err := k.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 2})
	require.NoError(t, err)
	require.EqualValues(t, 0, res.VotingPower)
	res, err = k.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 3})
	require.NoError(t, err)
	require.EqualValues(t, 40, res.VotingPower)
}

// TestTallyCostDoesNotGrowWithStaleSignals checks that signals stored for
// validators outside the bonded set do not add to the gas of a tally.
//
// The mock staking keeper charges no gas, so this test measures only the gas
// of signal store reads. Gas that the real staking keeper charges for
// iterating the bonded set is not covered here.
func TestTallyCostDoesNotGrowWithStaleSignals(t *testing.T) {
	tallyGas := func(stale int) uint64 {
		k, ctx, stakingKeeper := setup(t)
		for i := range stale {
			addr := sdk.ValAddress(binary.BigEndian.AppendUint32(make([]byte, 16), uint32(i)))
			stakingKeeper.unbonded[addr.String()] = struct{}{}
			k.SetValidatorVersion(ctx, addr, 2)
		}
		_, err := k.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: testutil.ValAddrs[0].String(),
			Version:          2,
		})
		require.NoError(t, err)

		ctx = ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
		threshold, err := k.GetVotingPowerThreshold(ctx)
		require.NoError(t, err)
		reached, _, err := k.TallyVotingPower(ctx, threshold.Int64())
		require.NoError(t, err)
		require.False(t, reached)
		return ctx.GasMeter().GasConsumed()
	}

	require.Equal(t, tallyGas(0), tallyGas(1000))
}

func TestTallyingLogic(t *testing.T) {
	upgradeKeeper, ctx, mockStakingKeeper := setup(t)
	_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[0].String(),
		Version:          0,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, types.ErrInvalidSignalVersion)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[0].String(),
		Version:          3,
	})
	require.NoError(t, err) // version 3 is valid because it is greater than the current version

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[0].String(),
		Version:          2,
	})
	require.NoError(t, err)

	res, err := upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	missingValidators, err := upgradeKeeper.GetMissingValidators(ctx, &types.QueryGetMissingValidatorsRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.Contains(t, missingValidators.MissingValidators, testutil.ValAddrs[1].String())
	require.Contains(t, missingValidators.MissingValidators, testutil.ValAddrs[2].String())
	require.Contains(t, missingValidators.MissingValidators, testutil.ValAddrs[3].String())
	require.EqualValues(t, 40, res.VotingPower)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 120, res.TotalVotingPower)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[2].String(),
		Version:          2,
	})
	require.NoError(t, err)

	res, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 99, res.VotingPower)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 120, res.TotalVotingPower)

	_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
	require.NoError(t, err)
	shouldUpgrade, upgrade := upgradeKeeper.ShouldUpgrade(ctx)
	require.False(t, shouldUpgrade)
	require.Equal(t, uint64(0), upgrade.AppVersion)

	// we now have 100/120
	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[1].String(),
		Version:          2,
	})
	require.NoError(t, err)
	res, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 100, res.VotingPower, res.VotingPower)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 120, res.TotalVotingPower)

	_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
	require.NoError(t, err)

	shouldUpgrade, upgrade = upgradeKeeper.ShouldUpgrade(ctx)
	require.False(t, shouldUpgrade) // should be false because upgrade height hasn't been reached.
	require.Equal(t, uint64(0), upgrade.AppVersion)

	ctx = ctx.WithBlockHeight(ctx.BlockHeight() + appconsts.GetUpgradeHeightDelay(appconsts.TestChainID, 0))

	shouldUpgrade, upgrade = upgradeKeeper.ShouldUpgrade(ctx)
	require.True(t, shouldUpgrade) // should be true because upgrade height has been reached.
	require.Equal(t, uint64(2), upgrade.AppVersion)

	upgradeKeeper.ResetTally(ctx)

	// update the version to 2
	ctx = ctx.WithBlockHeader(tmproto.Header{
		Version: cmtversion.Consensus{
			Block: 1,
			App:   2,
		},
	})

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[0].String(),
		Version:          3,
	})
	require.NoError(t, err)
	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[1].String(),
		Version:          2,
	})
	require.NoError(t, err)
	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[2].String(),
		Version:          2,
	})
	require.NoError(t, err)

	res, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 60, res.VotingPower)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 120, res.TotalVotingPower)

	missingValidators, err = upgradeKeeper.GetMissingValidators(ctx, &types.QueryGetMissingValidatorsRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.Contains(t, missingValidators.MissingValidators, testutil.ValAddrs[0].String())
	require.Contains(t, missingValidators.MissingValidators, testutil.ValAddrs[3].String())

	// remove one of the validators from the set
	delete(mockStakingKeeper.validators, testutil.ValAddrs[1].String())
	// the validator had 1 voting power, so we deduct it from the total
	mockStakingKeeper.totalVotingPower = mockStakingKeeper.totalVotingPower.SubRaw(1)

	res, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 59, res.VotingPower)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 119, res.TotalVotingPower)

	// That validator should not be able to signal a version
	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[1].String(),
		Version:          2,
	})
	require.Error(t, err)

	// resetting the tally should clear other votes
	upgradeKeeper.ResetTally(ctx)
	res, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 0, res.VotingPower)
}

// TestCanSkipVersion verifies that the signal keeper can upgrade to an app
// version greater than the next app version. Example: if the current version is
// 1, the next version is 2, but the chain can upgrade directly from 1 to 3.
func TestCanSkipVersion(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)
	require.Equal(t, uint64(1), ctx.BlockHeader().Version.App)

	validators := []sdk.ValAddress{
		testutil.ValAddrs[0],
		testutil.ValAddrs[1],
		testutil.ValAddrs[2],
		testutil.ValAddrs[3],
	}
	// signal version 3 for all validators
	for _, validator := range validators {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
			ValidatorAddress: validator.String(),
			Version:          3,
		})
		require.NoError(t, err)
	}

	_, err := upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
	require.NoError(t, err)

	isUpgradePending := upgradeKeeper.IsUpgradePending(ctx)
	require.True(t, isUpgradePending)
}

func TestEmptyStore(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)

	res, err := upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 0, res.VotingPower)
	// 120 is the summation in voting power of the four validators
	require.EqualValues(t, 120, res.TotalVotingPower)
}

func TestThresholdVotingPower(t *testing.T) {
	upgradeKeeper, ctx, mockStakingKeeper := setup(t)

	for _, tc := range []struct {
		total     int64
		threshold int64
	}{
		{total: 1, threshold: 1},
		{total: 2, threshold: 2},
		{total: 3, threshold: 3},
		{total: 6, threshold: 5},
		{total: 59, threshold: 50},
	} {
		mockStakingKeeper.totalVotingPower = sdkmath.NewInt(tc.total)
		threshold, err := upgradeKeeper.GetVotingPowerThreshold(ctx)
		assert.NoError(t, err)
		require.EqualValues(t, tc.threshold, threshold.Int64())
	}
}

// TestResetTally verifies that ResetTally resets the VotingPower for all
// versions to 0 and any pending upgrade is cleared.
func TestResetTally(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)

	_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[0].String(), Version: 2})
	require.NoError(t, err)
	resp, err := upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 2})
	require.NoError(t, err)
	assert.Equal(t, uint64(40), resp.VotingPower)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[1].String(), Version: 3})
	require.NoError(t, err)
	resp, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 3})
	require.NoError(t, err)
	assert.Equal(t, uint64(1), resp.VotingPower)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[2].String(), Version: 2})
	require.NoError(t, err)
	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[3].String(), Version: 2})
	require.NoError(t, err)

	_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
	require.NoError(t, err)

	assert.True(t, upgradeKeeper.IsUpgradePending(ctx))

	upgradeKeeper.ResetTally(ctx)

	resp, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 2})
	require.NoError(t, err)
	assert.Equal(t, uint64(0), resp.VotingPower)

	resp, err = upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{Version: 3})
	require.NoError(t, err)
	assert.Equal(t, uint64(0), resp.VotingPower)

	assert.False(t, upgradeKeeper.IsUpgradePending(ctx))
}

func TestTryUpgrade(t *testing.T) {
	t.Run("should return an error if an upgrade is already pending", func(t *testing.T) {
		upgradeKeeper, ctx, _ := setup(t)

		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[0].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[1].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[2].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[3].String(), Version: 2})
		require.NoError(t, err)

		// This TryUpgrade should succeed.
		_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
		require.NoError(t, err)

		// This TryUpgrade should fail because an upgrade is pending.
		_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
		require.Error(t, err)
		require.ErrorIs(t, err, types.ErrUpgradePending)
	})

	t.Run("should return an error if quorum version is less than or equal to the current version", func(t *testing.T) {
		upgradeKeeper, ctx, _ := setup(t)

		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[0].String(), Version: 1})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[1].String(), Version: 1})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[2].String(), Version: 1})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[3].String(), Version: 1})
		require.NoError(t, err)

		_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
		require.Error(t, err)
		require.ErrorIs(t, err, types.ErrInvalidUpgradeVersion)
	})

	t.Run("should emit custom event", func(t *testing.T) {
		upgradeKeeper, ctx, _ := setup(t)
		signerAddr := "celestia1test1234567890abcdef"
		ctx = ctx.WithEventManager(sdk.NewEventManager())

		_, err := upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{
			Signer: signerAddr,
		})
		require.NoError(t, err)

		events := ctx.EventManager().Events()
		require.Len(t, events, 1)

		event := events[0]
		require.Equal(t, types.EventTypeTryUpgrade, event.Type)
		require.Len(t, event.Attributes, 2)

		var signerAttribute, actionAttribute sdk.Attribute
		for _, attr := range event.Attributes {
			switch attr.Key {
			case types.AttributeKeySigner:
				signerAttribute = sdk.Attribute{Key: attr.Key, Value: attr.Value}
			case sdk.AttributeKeyAction:
				actionAttribute = sdk.Attribute{Key: attr.Key, Value: attr.Value}
			}
		}

		require.Equal(t, types.AttributeKeySigner, signerAttribute.Key)
		require.Equal(t, signerAddr, signerAttribute.Value)
		require.Equal(t, sdk.AttributeKeyAction, actionAttribute.Key)
		require.Equal(t, types.URLMsgTryUpgrade, actionAttribute.Value)
	})
}

func TestGetUpgrade(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)

	t.Run("should return an empty upgrade if no upgrade is pending", func(t *testing.T) {
		got, err := upgradeKeeper.GetUpgrade(ctx, &types.QueryGetUpgradeRequest{})
		require.NoError(t, err)
		assert.Nil(t, got.Upgrade)
	})

	t.Run("should return an upgrade if an upgrade is pending", func(t *testing.T) {
		_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[0].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[1].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[2].String(), Version: 2})
		require.NoError(t, err)
		_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: testutil.ValAddrs[3].String(), Version: 2})
		require.NoError(t, err)

		// This TryUpgrade should succeed.
		_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
		require.NoError(t, err)

		got, err := upgradeKeeper.GetUpgrade(ctx, &types.QueryGetUpgradeRequest{})
		require.NoError(t, err)
		assert.Equal(t, uint64(2), got.Upgrade.AppVersion)
		assert.Equal(t, appconsts.GetUpgradeHeightDelay(appconsts.TestChainID, 0), got.Upgrade.UpgradeHeight)
	})
}

func TestTallyAfterTryUpgrade(t *testing.T) {
	upgradeKeeper, ctx, _ := setup(t)

	_, err := upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[0].String(),
		Version:          3,
	})
	require.NoError(t, err)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[1].String(),
		Version:          3,
	})
	require.NoError(t, err)

	_, err = upgradeKeeper.SignalVersion(ctx, &types.MsgSignalVersion{
		ValidatorAddress: testutil.ValAddrs[2].String(),
		Version:          3,
	})
	require.NoError(t, err)

	_, err = upgradeKeeper.TryUpgrade(ctx, &types.MsgTryUpgrade{})
	require.NoError(t, err)

	// Previously there was a bug where querying for the version tally after a
	// successful try upgrade would result in a panic. See
	// https://github.com/celestiaorg/celestia-app/issues/4007
	res, err := upgradeKeeper.VersionTally(ctx, &types.QueryVersionTallyRequest{
		Version: 2,
	})
	require.NoError(t, err)
	require.EqualValues(t, 100, res.ThresholdPower)
	require.EqualValues(t, 120, res.TotalVotingPower)
}

func setup(t *testing.T) (signal.Keeper, sdk.Context, *mockStakingKeeper) {
	signalStore := storetypes.NewKVStoreKey(types.StoreKey)
	db := dbm.NewMemDB()
	stateStore := store.NewCommitMultiStore(db, log.NewNopLogger(), metrics.NoOpMetrics{})
	stateStore.MountStoreWithDB(signalStore, storetypes.StoreTypeIAVL, nil)
	require.NoError(t, stateStore.LoadLatestVersion())
	mockCtx := sdk.NewContext(stateStore, tmproto.Header{
		Version: cmtversion.Consensus{
			Block: 1,
			App:   1,
		},
	}, false, log.NewNopLogger()).WithHeaderInfo(header.Info{
		ChainID: appconsts.TestChainID, // TryUpgrade reads chainID from header info, not block header.
	})
	mockStakingKeeper := newMockStakingKeeper(
		map[string]int64{
			testutil.ValAddrs[0].String(): 40,
			testutil.ValAddrs[1].String(): 1,
			testutil.ValAddrs[2].String(): 59,
			testutil.ValAddrs[3].String(): 20,
		},
	)
	config := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	upgradeKeeper := signal.NewKeeper(config.Codec, signalStore, mockStakingKeeper, headerVersionGetter{})
	return upgradeKeeper, mockCtx, mockStakingKeeper
}

// headerVersionGetter reads the app version from the block header that these
// unit tests build by hand. The app reads it from the consensus params instead,
// because the FinalizeBlock header carries no app version.
type headerVersionGetter struct{}

func (headerVersionGetter) AppVersion(ctx context.Context) (uint64, error) {
	return sdk.UnwrapSDKContext(ctx).BlockHeader().Version.App, nil
}

var _ signal.StakingKeeper = (*mockStakingKeeper)(nil)

type mockStakingKeeper struct {
	totalVotingPower sdkmath.Int
	validators       map[string]int64
	// unbonded holds validators that exist but are not bonded.
	unbonded map[string]struct{}
}

func newMockStakingKeeper(validators map[string]int64) *mockStakingKeeper {
	totalVotingPower := sdkmath.NewInt(0)
	for addr, power := range validators {
		totalVotingPower = totalVotingPower.AddRaw(power)
		if _, err := sdk.ValAddressFromBech32(addr); err != nil {
			panic(err)
		}
	}
	return &mockStakingKeeper{
		totalVotingPower: totalVotingPower,
		validators:       validators,
		unbonded:         map[string]struct{}{},
	}
}

func (m *mockStakingKeeper) GetLastTotalPower(_ context.Context) (sdkmath.Int, error) {
	return m.totalVotingPower, nil
}

func (m *mockStakingKeeper) GetLastValidatorPower(_ context.Context, addr sdk.ValAddress) (int64, error) {
	addrStr := addr.String()
	if power, ok := m.validators[addrStr]; ok {
		return power, nil
	}
	return 0, nil
}

func (m *mockStakingKeeper) GetValidator(_ context.Context, addr sdk.ValAddress) (validator stakingtypes.Validator, err error) {
	addrStr := addr.String()
	if _, ok := m.validators[addrStr]; ok {
		return stakingtypes.Validator{
			Status:          stakingtypes.Bonded,
			Description:     stakingtypes.Description{Moniker: addrStr},
			OperatorAddress: addrStr,
		}, nil
	}
	if _, ok := m.unbonded[addrStr]; ok {
		return stakingtypes.Validator{
			Status:          stakingtypes.Unbonded,
			Description:     stakingtypes.Description{Moniker: addrStr},
			OperatorAddress: addrStr,
		}, nil
	}
	return stakingtypes.Validator{}, stakingtypes.ErrNoValidatorFound
}

func (m *mockStakingKeeper) IterateLastValidatorPowers(_ context.Context, cb func(operator sdk.ValAddress, power int64) (stop bool)) error {
	addrs := make([]string, 0, len(m.validators))
	for addr := range m.validators {
		addrs = append(addrs, addr)
	}
	sort.Strings(addrs)
	for _, addr := range addrs {
		valAddr, err := sdk.ValAddressFromBech32(addr)
		if err != nil {
			return err
		}
		if cb(valAddr, m.validators[addr]) {
			break
		}
	}
	return nil
}

func (m *mockStakingKeeper) IterateValidators(_ context.Context, cb func(index int64, validator stakingtypes.ValidatorI) (stop bool)) error {
	index := int64(0)
	for addr := range m.validators {
		valAddr, err := sdk.ValAddressFromBech32(addr)
		if err != nil {
			panic(err)
		}
		validator, err := m.GetValidator(context.Background(), valAddr)
		if err != nil {
			fmt.Println("error in getting validator", err)
			continue
		}
		if cb(index, validator) {
			break
		}
		index++
	}
	return nil
}

func TestCortoUpgradeDelayUsesSchedulingVersion(t *testing.T) {
	for _, version := range []uint64{11, 12} {
		k, ctx, _ := setup(t)
		header := ctx.BlockHeader()
		header.Version.App = version
		ctx = ctx.WithBlockHeader(header).WithBlockHeight(100).WithHeaderInfo(headerinfoForCorto(100))
		for _, addr := range testutil.ValAddrs[:4] {
			_, err := k.SignalVersion(ctx, &types.MsgSignalVersion{ValidatorAddress: addr.String(), Version: 13})
			require.NoError(t, err)
		}
		_, err := k.TryUpgrade(ctx, &types.MsgTryUpgrade{})
		require.NoError(t, err)
		delay := appconsts.CortoUpgradeHeightDelay
		if version == 12 {
			delay = 4_500
		}
		got, err := k.GetUpgrade(ctx, &types.QueryGetUpgradeRequest{})
		require.NoError(t, err)
		require.Equal(t, int64(100)+delay, got.Upgrade.UpgradeHeight)
		// Changing the current version cannot reschedule an already pending upgrade.
		header.Version.App = 12
		_, err = k.TryUpgrade(ctx.WithBlockHeader(header), &types.MsgTryUpgrade{})
		require.ErrorIs(t, err, types.ErrUpgradePending)
		got, err = k.GetUpgrade(ctx, &types.QueryGetUpgradeRequest{})
		require.NoError(t, err)
		require.Equal(t, int64(100)+delay, got.Upgrade.UpgradeHeight)
		ready, _ := k.ShouldUpgrade(ctx.WithBlockHeight(100 + delay - 1))
		require.False(t, ready)
		ready, _ = k.ShouldUpgrade(ctx.WithBlockHeight(100 + delay))
		require.True(t, ready)
	}
}

func headerinfoForCorto(height int64) header.Info {
	return header.Info{ChainID: appconsts.CortoChainID, Height: height}
}
