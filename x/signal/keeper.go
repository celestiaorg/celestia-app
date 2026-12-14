package signal

import (
	"context"
	"encoding/binary"
	"errors"

	"cosmossdk.io/math"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/x/signal/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// Keeper implements the MsgServer and QueryServer interfaces
var (
	_ types.MsgServer   = &Keeper{}
	_ types.QueryServer = Keeper{}
)

const (
	// thresholdNumerator and thresholdDenominator give the fraction of voting
	// power required to signal for a version change: 5/6, the midpoint between
	// 2/3 and 3/3, which gives 1/6 fault tolerance to halting the network
	// during an upgrade period. It can only change in a new app version.
	thresholdNumerator   = 5
	thresholdDenominator = 6
)

type Keeper struct {
	// binaryCodec is used to marshal and unmarshal data from the store.
	binaryCodec codec.BinaryCodec

	// storeKey is key that is used to fetch the signal store from the multi
	// store.
	storeKey storetypes.StoreKey

	// stakingKeeper is used to fetch validators to calculate the total power
	// signalled to a version.
	stakingKeeper StakingKeeper

	// versionGetter returns the current app version from the consensus
	// params. The block header can not be used because it carries no app
	// version during FinalizeBlock.
	versionGetter VersionGetter
}

// NewKeeper returns a signal keeper.
func NewKeeper(
	binaryCodec codec.BinaryCodec,
	storeKey storetypes.StoreKey,
	stakingKeeper StakingKeeper,
	versionGetter VersionGetter,
) Keeper {
	return Keeper{
		binaryCodec:   binaryCodec,
		storeKey:      storeKey,
		stakingKeeper: stakingKeeper,
		versionGetter: versionGetter,
	}
}

// SignalVersion is a method required by the MsgServer interface.
func (k Keeper) SignalVersion(ctx context.Context, req *types.MsgSignalVersion) (*types.MsgSignalVersionResponse, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)

	if k.IsUpgradePending(sdkCtx) {
		return &types.MsgSignalVersionResponse{}, types.ErrUpgradePending.Wrapf("can not signal version")
	}

	valAddr, err := sdk.ValAddressFromBech32(req.ValidatorAddress)
	if err != nil {
		return nil, err
	}

	currentVersion, err := k.versionGetter.AppVersion(sdkCtx)
	if err != nil {
		return nil, err
	}
	if req.Version < currentVersion {
		return nil, types.ErrInvalidSignalVersion.Wrapf("signalled version %d, current version %d", req.Version, currentVersion)
	}

	val, err := k.stakingKeeper.GetValidator(sdkCtx, valAddr)
	if err != nil {
		return nil, err
	}
	// Only bonded validators can add a signal, so the store holds only
	// validators that were bonded when they signalled. A validator that left the
	// bonded set can still replace its stored signal, so an old signal is not
	// counted again when it rejoins.
	if !val.IsBonded() && !sdkCtx.KVStore(k.storeKey).Has(valAddr) {
		return nil, types.ErrValidatorNotBonded.Wrapf("validator %s", req.ValidatorAddress)
	}

	k.SetValidatorVersion(sdkCtx, valAddr, req.Version)

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeSignalVersion,
			sdk.NewAttribute(types.AttributeKeyValidatorAddress, req.ValidatorAddress),
			sdk.NewAttribute(sdk.AttributeKeyAction, types.URLMsgSignalVersion),
		),
	)

	return &types.MsgSignalVersionResponse{}, nil
}

// TryUpgrade is a method required by the MsgServer interface. It tallies the
// voting power that has voted on each version. If one version has reached a
// quorum, an upgrade is persisted to the store. The upgrade is used by the
// application later when it is time to upgrade to that version.
func (k *Keeper) TryUpgrade(ctx context.Context, req *types.MsgTryUpgrade) (*types.MsgTryUpgradeResponse, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)

	if k.IsUpgradePending(sdkCtx) {
		return &types.MsgTryUpgradeResponse{}, types.ErrUpgradePending.Wrapf("can not try upgrade")
	}

	threshold, err := k.GetVotingPowerThreshold(sdkCtx)
	if err != nil {
		return nil, err
	}

	hasQuorum, version, err := k.TallyVotingPower(sdkCtx, threshold.Int64())
	if err != nil {
		return nil, err
	}

	if hasQuorum {
		appVersion, err := k.versionGetter.AppVersion(sdkCtx)
		if err != nil {
			return nil, err
		}
		if version <= appVersion {
			return &types.MsgTryUpgradeResponse{}, types.ErrInvalidUpgradeVersion.Wrapf("can not upgrade to version %v because it is less than or equal to current version %v", version, appVersion)
		}
		header := sdkCtx.HeaderInfo()
		upgrade := types.Upgrade{
			AppVersion:    version,
			UpgradeHeight: header.Height + appconsts.GetUpgradeHeightDelay(header.ChainID, appVersion),
		}
		k.setUpgrade(sdkCtx, upgrade)
	}

	sdkCtx.EventManager().EmitEvent(
		sdk.NewEvent(
			types.EventTypeTryUpgrade,
			sdk.NewAttribute(types.AttributeKeySigner, req.Signer),
			sdk.NewAttribute(sdk.AttributeKeyAction, types.URLMsgTryUpgrade),
		),
	)

	return &types.MsgTryUpgradeResponse{}, nil
}

// VersionTally enables a client to query for the tally of voting power has
// signalled for a particular version.
func (k Keeper) VersionTally(ctx context.Context, req *types.QueryVersionTallyRequest) (*types.QueryVersionTallyResponse, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	totalVotingPower, err := k.stakingKeeper.GetLastTotalPower(sdkCtx)
	if err != nil {
		return nil, err
	}
	currentVotingPower := math.NewInt(0)
	store := sdkCtx.KVStore(k.storeKey)
	err = k.stakingKeeper.IterateLastValidatorPowers(sdkCtx, func(valAddress sdk.ValAddress, power int64) bool {
		if value := store.Get(valAddress); value != nil && VersionFromBytes(value) == req.Version {
			currentVotingPower = currentVotingPower.AddRaw(power)
		}
		return false
	})
	if err != nil {
		return nil, err
	}

	threshold, err := k.GetVotingPowerThreshold(sdkCtx)
	if err != nil {
		return nil, err
	}

	return &types.QueryVersionTallyResponse{
		VotingPower:      currentVotingPower.Uint64(),
		ThresholdPower:   threshold.Uint64(),
		TotalVotingPower: totalVotingPower.Uint64(),
	}, nil
}

// GetMissingValidators returns the validators that have not yet signalled for a particular version
func (k Keeper) GetMissingValidators(ctx context.Context, req *types.QueryGetMissingValidatorsRequest) (*types.QueryGetMissingValidatorsResponse, error) {
	sdkCtx := sdk.UnwrapSDKContext(ctx)
	missingValidators := make([]string, 0)

	// Use IterateValidators to iterate over all validators
	err := k.stakingKeeper.IterateValidators(sdkCtx, func(index int64, validator stakingtypes.ValidatorI) (stop bool) {
		valAddr, err := sdk.ValAddressFromBech32(validator.GetOperator())
		if err != nil {
			return false
		}

		// Check if this validator has voting power (is bonded)
		power, err := k.stakingKeeper.GetLastValidatorPower(sdkCtx, valAddr)
		if err != nil {
			return false
		}

		// Only consider validators with non-zero voting power
		if power <= 0 {
			return false
		}

		// Check if this validator has voted for the requested version
		store := sdkCtx.KVStore(k.storeKey)
		votedVersionBytes := store.Get(valAddr)

		// If validator hasn't voted or voted for a different version, add to missing list
		if votedVersionBytes == nil {
			// Validator hasn't voted at all
			missingValidators = append(missingValidators, validator.GetMoniker())
		} else {
			votedVersion := VersionFromBytes(votedVersionBytes)
			if votedVersion != req.Version {
				// Validator voted for a different version
				missingValidators = append(missingValidators, validator.GetMoniker())
			}
		}

		return false // Continue iteration
	})
	if err != nil {
		return nil, err
	}

	return &types.QueryGetMissingValidatorsResponse{MissingValidators: missingValidators}, nil
}

// SetValidatorVersion saves a signalled version for a validator.
func (k Keeper) SetValidatorVersion(ctx sdk.Context, valAddress sdk.ValAddress, version uint64) {
	store := ctx.KVStore(k.storeKey)
	store.Set(valAddress, VersionToBytes(version))
}

// DeleteValidatorVersion deletes a signalled version for a validator.
func (k Keeper) DeleteValidatorVersion(ctx sdk.Context, valAddress sdk.ValAddress) {
	store := ctx.KVStore(k.storeKey)
	store.Delete(valAddress)
}

// TallyVotingPower tallies the voting power for each version and returns true
// and the version if any version has reached the quorum in voting power.
// Returns false and 0 otherwise. It walks the last validator set, not the
// signal store, so its cost is bounded by the number of bonded validators.
func (k Keeper) TallyVotingPower(ctx sdk.Context, threshold int64) (bool, uint64, error) {
	versionToPower := make(map[uint64]int64)
	store := ctx.KVStore(k.storeKey)
	var (
		reached    bool
		winner     uint64
		iterateErr error
	)
	err := k.stakingKeeper.IterateLastValidatorPowers(ctx, func(valAddress sdk.ValAddress, power int64) bool {
		value := store.Get(valAddress)
		if value == nil {
			return false
		}
		// check that the validator is still part of the bonded set
		val, err := k.stakingKeeper.GetValidator(ctx, valAddress)
		if err != nil {
			if errors.Is(err, stakingtypes.ErrNoValidatorFound) {
				return false
			}
			iterateErr = err
			return true
		}
		if !val.IsBonded() {
			return false
		}
		version := VersionFromBytes(value)
		versionToPower[version] += power
		if versionToPower[version] >= threshold {
			reached, winner = true, version
			return true
		}
		return false
	})
	if err != nil {
		return false, 0, err
	}
	if iterateErr != nil {
		return false, 0, iterateErr
	}
	return reached, winner, nil
}

// GetVotingPowerThreshold returns the voting power threshold required to
// upgrade to a new version.
func (k Keeper) GetVotingPowerThreshold(ctx sdk.Context) (math.Int, error) {
	totalVotingPower, err := k.stakingKeeper.GetLastTotalPower(ctx)
	if err != nil {
		return math.ZeroInt(), err
	}

	// ceil(total * 5 / 6), computed with integers. Multiplying by the 18-digit
	// decimal 5/6 can round one below the exact ceiling once the total power
	// reaches 5e17.
	numerator := totalVotingPower.MulRaw(thresholdNumerator).AddRaw(thresholdDenominator - 1)
	return numerator.QuoRaw(thresholdDenominator), nil
}

// ShouldUpgrade returns whether the signalling mechanism has concluded that the
// network is ready to upgrade and the upgrade. It returns false
// and an empty upgrade if no version has reached quorum.
func (k *Keeper) ShouldUpgrade(ctx sdk.Context) (isQuorumVersion bool, upgrade types.Upgrade) {
	upgrade, ok := k.getUpgrade(ctx)
	if !ok {
		return false, types.Upgrade{}
	}

	hasUpgradeHeightBeenReached := ctx.BlockHeight() >= upgrade.UpgradeHeight
	if hasUpgradeHeightBeenReached {
		return true, upgrade
	}
	return false, types.Upgrade{}
}

// ResetTally resets the tally after a version change. It iterates over the
// store and deletes all versions. It also resets the quorumVersion and
// upgradeHeight to 0.
func (k *Keeper) ResetTally(ctx sdk.Context) {
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(nil, nil)
	defer iterator.Close()
	// delete the value in the upgrade key and all signals.
	for ; iterator.Valid(); iterator.Next() {
		store.Delete(iterator.Key())
	}
}

func VersionToBytes(version uint64) []byte {
	return binary.BigEndian.AppendUint64(nil, version)
}

func VersionFromBytes(version []byte) uint64 {
	// Guard against malformed values that could land in the per-validator
	// store via a future migration or hand-edited state. The canonical encoding
	// (VersionToBytes) always produces 8 bytes; anything else is treated as
	// "no recognised version".
	if len(version) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(version)
}

// GetUpgrade returns the current upgrade information.
func (k Keeper) GetUpgrade(ctx context.Context, _ *types.QueryGetUpgradeRequest) (*types.QueryGetUpgradeResponse, error) {
	upgrade, ok := k.getUpgrade(sdk.UnwrapSDKContext(ctx))
	if !ok {
		return &types.QueryGetUpgradeResponse{}, nil
	}
	return &types.QueryGetUpgradeResponse{Upgrade: &upgrade}, nil
}

// IsUpgradePending returns true if an app version has reached quorum and the
// chain should upgrade to the app version at the upgrade height. While the
// keeper has an upgrade pending the SignalVersion and TryUpgrade messages will
// be rejected.
func (k *Keeper) IsUpgradePending(ctx sdk.Context) bool {
	_, ok := k.getUpgrade(ctx)
	return ok
}

// getUpgrade returns the current upgrade information from the store.
// If an upgrade is found, it returns the upgrade object and true.
// If no upgrade is found, it returns an empty upgrade object and false.
func (k *Keeper) getUpgrade(ctx sdk.Context) (upgrade types.Upgrade, ok bool) {
	store := ctx.KVStore(k.storeKey)
	value := store.Get(types.UpgradeKey)
	if value == nil {
		return types.Upgrade{}, false
	}
	k.binaryCodec.MustUnmarshal(value, &upgrade)
	return upgrade, true
}

// setUpgrade sets the upgrade in the store.
func (k *Keeper) setUpgrade(ctx sdk.Context, upgrade types.Upgrade) {
	store := ctx.KVStore(k.storeKey)
	value := k.binaryCodec.MustMarshal(&upgrade)
	store.Set(types.UpgradeKey, value)
}
