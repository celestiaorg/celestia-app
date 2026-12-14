package app

import (
	"cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v13/app/ante"
	"github.com/celestiaorg/celestia-app/v13/app/params"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	coretypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// GovParamFilters returns the params that require a hardfork to change, and
// cannot be changed via governance.
func (app *App) GovParamFilters() map[string]ante.ParamFilter {
	return map[string]ante.ParamFilter{
		sdk.MsgTypeURL((*banktypes.MsgUpdateParams)(nil)):      bankParamFilter,
		sdk.MsgTypeURL((*banktypes.MsgSetSendEnabled)(nil)):    bankSendEnabledFilter,
		sdk.MsgTypeURL((*stakingtypes.MsgUpdateParams)(nil)):   stakingParamFilter,
		sdk.MsgTypeURL((*consensustypes.MsgUpdateParams)(nil)): app.consensusParamFilterWithMaxBytesFloor,
	}
}

// consensusParamFilterWithMaxBytesFloor runs consensusParamFilter and rejects
// a block.max_bytes below the floor for staking's max_validators. It checks a
// proposal at submission; checkStoredBlockMaxBytesFloor checks it again when
// it executes, against the state then.
func (app *App) consensusParamFilterWithMaxBytesFloor(ctx sdk.Context, msg sdk.Msg) error {
	if err := consensusParamFilter(ctx, msg); err != nil {
		return err
	}
	stakingParams, err := app.StakingKeeper.GetParams(ctx)
	if err != nil {
		return err
	}
	update := msg.(*consensustypes.MsgUpdateParams) // consensusParamFilter checked the type
	return checkBlockMaxBytesFloor(update.Block.GetMaxBytes(), update.Evidence.GetMaxBytes(), stakingParams.MaxValidators)
}

// checkStoredBlockMaxBytesFloor checks the stored block.max_bytes against the
// floor for the stored max_validators. The gov router runs it after a proposal
// message updates either, because other messages or proposals can change one
// of them between submission and execution.
func (app *App) checkStoredBlockMaxBytesFloor(ctx sdk.Context) error {
	consensusParams, err := app.ConsensusKeeper.ParamsStore.Get(ctx)
	if err != nil {
		return err
	}
	stakingParams, err := app.StakingKeeper.GetParams(ctx)
	if err != nil {
		return err
	}
	return checkBlockMaxBytesFloor(consensusParams.Block.GetMaxBytes(), consensusParams.Evidence.GetMaxBytes(), stakingParams.MaxValidators)
}

// checkBlockMaxBytesFloor rejects a block.max_bytes too small for the header,
// evidence and a commit from maxValidators signers. Below it celestia-core's
// MaxDataBytes panics on every node. ML-DSA-65 commit sizing raised the floor
// for every key type, to about 336.5 KB at 100 validators.
func checkBlockMaxBytesFloor(maxBytes, evidenceMaxBytes int64, maxValidators uint32) error {
	// -1 means celestia-core's MaxBlockSizeBytes; 0 is unset, which only
	// happens in a context without consensus params.
	if maxBytes <= 0 {
		return nil
	}
	floor := coretypes.MaxOverheadForBlock + coretypes.MaxHeaderBytes + coretypes.MaxCommitBytes(int(maxValidators)) + evidenceMaxBytes
	if maxBytes < floor {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "block max bytes %d is below %d, the size of a header, evidence and a commit from %d validators", maxBytes, floor, maxValidators)
	}
	return nil
}

// bankParamFilter checks if the parameters in the MsgUpdateParams ensures that only valid changes are allowed.
func bankParamFilter(_ sdk.Context, msg sdk.Msg) error {
	msgUpdateParams, ok := msg.(*banktypes.MsgUpdateParams)
	if !ok {
		return errors.Wrapf(sdkerrors.ErrInvalidType, "expected %T, got %T", (*banktypes.MsgUpdateParams)(nil), msg)
	}

	// ensure SendEnabled is not modified.
	//nolint:staticcheck
	if len(msgUpdateParams.Params.SendEnabled) > 0 || !msgUpdateParams.Params.DefaultSendEnabled {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "modification of SendEnabled is not allowed")
	}

	return nil
}

// bankSendEnabledFilter rejects every MsgSetSendEnabled, because send-enabled
// flags can only change in a hardfork.
func bankSendEnabledFilter(_ sdk.Context, msg sdk.Msg) error {
	if _, ok := msg.(*banktypes.MsgSetSendEnabled); !ok {
		return errors.Wrapf(sdkerrors.ErrInvalidType, "expected %T, got %T", (*banktypes.MsgSetSendEnabled)(nil), msg)
	}
	return errors.Wrapf(sdkerrors.ErrUnauthorized, "modification of SendEnabled is not allowed")
}

// stakingParamFilter ensures that the parameters in the MsgUpdateParams contain only valid changes.
func stakingParamFilter(ctx sdk.Context, msg sdk.Msg) error {
	msgUpdateParams, ok := msg.(*stakingtypes.MsgUpdateParams)
	if !ok {
		return errors.Wrapf(sdkerrors.ErrInvalidType, "expected %T, got %T", (*stakingtypes.MsgUpdateParams)(nil), msg)
	}

	if msgUpdateParams.Params.BondDenom != params.BondDenom {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid bond denom: expected %s, got %s", params.BondDenom, msgUpdateParams.Params.BondDenom)
	}

	want := appconsts.GetUnbondingTime(ctx.ChainID(), ctx.ConsensusParams().Version.GetApp())
	if msgUpdateParams.Params.UnbondingTime != want {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid unbonding time: expected %s, got %s", want, msgUpdateParams.Params.UnbondingTime)
	}

	cp := ctx.ConsensusParams()
	return checkBlockMaxBytesFloor(cp.Block.GetMaxBytes(), cp.Evidence.GetMaxBytes(), msgUpdateParams.Params.MaxValidators)
}

// consensusParamFilter checks if the parameters in the MsgUpdateParams ensures that only valid changes are allowed.
func consensusParamFilter(ctx sdk.Context, msg sdk.Msg) error {
	msgUpdateParams, ok := msg.(*consensustypes.MsgUpdateParams)
	if !ok {
		return errors.Wrapf(sdkerrors.ErrInvalidType, "expected %T, got %T", (*consensustypes.MsgUpdateParams)(nil), msg)
	}

	updateParams, err := msgUpdateParams.ToProtoConsensusParams()
	if err != nil {
		return err
	}

	if !appconsts.ValidatorPubKeyTypesAllowed(ctx.ConsensusParams().Validator.GetPubKeyTypes(), updateParams.Validator.GetPubKeyTypes()) {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid validator parameters")
	}

	evidenceParams := EvidenceParams()
	evidenceParams.MaxAgeDuration, evidenceParams.MaxAgeNumBlocks = appconsts.GetEvidenceAgeLimits(ctx.ChainID(), ctx.ConsensusParams().Version.GetApp())
	if !updateParams.Evidence.Equal(evidenceParams) {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid evidence parameters")
	}

	return nil
}
