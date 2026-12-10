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
		sdk.MsgTypeURL((*consensustypes.MsgUpdateParams)(nil)): consensusParamFilter,
	}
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

	return nil
}

// consensusParamFilter checks if the parameters in the MsgUpdateParams ensures that only valid changes are allowed.
func consensusParamFilter(ctx sdk.Context, msg sdk.Msg) error {
	msgUpdateParams, ok := msg.(*consensustypes.MsgUpdateParams)
	if !ok {
		return errors.Wrapf(sdkerrors.ErrInvalidType, "expected %T, got %T", (*consensustypes.MsgUpdateParams)(nil), msg)
	}

	validatorParams := coretypes.DefaultConsensusParams().ToProto().Validator
	updateParams, err := msgUpdateParams.ToProtoConsensusParams()
	if err != nil {
		return err
	}

	if !updateParams.Validator.Equal(validatorParams) {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid validator parameters")
	}

	evidenceParams := EvidenceParams()
	evidenceParams.MaxAgeDuration, evidenceParams.MaxAgeNumBlocks = appconsts.GetEvidenceAgeLimits(ctx.ChainID(), ctx.ConsensusParams().Version.GetApp())
	if !updateParams.Evidence.Equal(evidenceParams) {
		return errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid evidence parameters")
	}

	return nil
}
