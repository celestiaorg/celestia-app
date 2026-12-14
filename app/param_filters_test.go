package app

import (
	"sync"
	"testing"
	"time"

	"cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v13/app/ante"
	"github.com/celestiaorg/celestia-app/v13/app/params"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	tmproto "github.com/cometbft/cometbft/proto/tendermint/types"
	coretypes "github.com/cometbft/cometbft/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestGovParamFilters tests the functionality of retrieving governance parameter filters from the app.
// It ensures that the filters list is properly populated and contains the expected message types.
func TestGovParamFilters(t *testing.T) {
	app := &App{checkStateMu: &sync.RWMutex{}}
	filters := app.GovParamFilters()

	require.NotEmpty(t, filters)
	// ensure all keys are present in the map
	require.Contains(t, filters, sdk.MsgTypeURL((*banktypes.MsgUpdateParams)(nil)))
	require.Contains(t, filters, sdk.MsgTypeURL((*stakingtypes.MsgUpdateParams)(nil)))
	require.Contains(t, filters, sdk.MsgTypeURL((*consensustypes.MsgUpdateParams)(nil)))
}

// TestBankParamFilter tests the filtering logic for banktypes.MsgUpdateParams.
// It ensures that changes to parameters are correctly authorized, invalid message types
// return proper errors, and empty or default parameters are allowed without issues.
func TestBankParamFilter(t *testing.T) {
	tests := []struct {
		name        string
		params      sdk.Msg
		expectedErr error
	}{
		{
			name: "valid case: no SendEnabled modifications",
			params: &banktypes.MsgUpdateParams{
				Params: banktypes.Params{
					SendEnabled:        nil, //nolint:staticcheck
					DefaultSendEnabled: true,
				},
			},
			expectedErr: nil,
		},
		{
			name: "invalid case: SendEnabled modifications",
			params: &banktypes.MsgUpdateParams{
				Params: banktypes.Params{
					SendEnabled:        []*banktypes.SendEnabled{{Denom: "atom", Enabled: true}}, //nolint:staticcheck
					DefaultSendEnabled: true,
				},
			},
			expectedErr: sdkerrors.ErrUnauthorized,
		},
		{
			name:        "invalid type passed to bankParamFilter",
			params:      &stakingtypes.MsgUpdateParams{},
			expectedErr: sdkerrors.ErrInvalidType,
		},
		{
			name: "success case: empty Params (allowed by default)",
			params: &banktypes.MsgUpdateParams{
				Params: banktypes.Params{
					SendEnabled:        []*banktypes.SendEnabled{}, //nolint:staticcheck
					DefaultSendEnabled: true,
				},
			},
			expectedErr: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := bankParamFilter(sdk.Context{}, tt.params)
			if tt.expectedErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.True(t, errors.IsOf(err, tt.expectedErr))
			}
		})
	}
}

// TestStakingParamFilter tests the filtering logic for staking parameter update messages.
// It ensures that valid staking parameters or defaults are allowed, while invalid or unauthorized
// changes, as well as incorrect message types, return appropriate errors.
func TestStakingParamFilter(t *testing.T) {
	tests := []struct {
		name        string
		params      sdk.Msg
		expectedErr error
	}{
		{
			name: "valid case: default params",
			params: &stakingtypes.MsgUpdateParams{
				Params: stakingtypes.Params{
					BondDenom:     params.BondDenom,
					UnbondingTime: appconsts.UnbondingTime,
				},
			},
			expectedErr: nil,
		},
		{
			name: "invalid case: invalid bond denom",
			params: &stakingtypes.MsgUpdateParams{
				Params: stakingtypes.Params{
					BondDenom: "invalid",
				},
			},
			expectedErr: sdkerrors.ErrUnauthorized,
		},
		{
			name: "invalid case: invalid unbonding time",
			params: &stakingtypes.MsgUpdateParams{
				Params: stakingtypes.Params{
					BondDenom:     params.BondDenom,
					UnbondingTime: time.Hour * 48, // Different from default
				},
			},
			expectedErr: sdkerrors.ErrUnauthorized,
		},
		{
			name:        "invalid case: invalid type",
			params:      &banktypes.MsgUpdateParams{},
			expectedErr: sdkerrors.ErrInvalidType,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := stakingParamFilter(sdk.Context{}, tt.params)
			if tt.expectedErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.True(t, errors.IsOf(err, tt.expectedErr))
			}
		})
	}
}

// TestConsensusParamFilter tests filtering logic for consensus parameter update messages.
// It ensures that messages with default or acceptable parameters are allowed, while
// messages with unauthorized changes or invalid message types return an error.
func TestConsensusParamFilter(t *testing.T) {
	tests := []struct {
		name        string
		msg         sdk.Msg
		expectedErr error
	}{
		{
			name: "valid case: default params",
			msg: &consensustypes.MsgUpdateParams{
				Authority: "authority",
				Block:     coretypes.DefaultConsensusParams().ToProto().Block,
				Evidence:  EvidenceParams(),
				Validator: coretypes.DefaultConsensusParams().ToProto().Validator,
				Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
			},
			expectedErr: nil,
		},
		{
			name: "valid case: modified block params",
			msg: &consensustypes.MsgUpdateParams{
				Authority: "authority",
				Block: &tmproto.BlockParams{
					MaxGas:   coretypes.DefaultConsensusParams().Block.MaxGas + 5000000, // modified value
					MaxBytes: coretypes.DefaultConsensusParams().Block.MaxBytes,
				},
				Evidence:  EvidenceParams(),
				Validator: coretypes.DefaultConsensusParams().ToProto().Validator,
				Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
			},
			expectedErr: nil,
		},
		{
			name: "invalid case: non-default validator params",
			msg: &consensustypes.MsgUpdateParams{
				Authority: "authority",
				Block:     coretypes.DefaultConsensusParams().ToProto().Block,
				Evidence:  EvidenceParams(),
				Validator: &tmproto.ValidatorParams{PubKeyTypes: []string{"invalid-type"}}, // Non-default value
				Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
			},
			expectedErr: errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid validator parameters"),
		},
		{
			name:        "invalid case: incorrect message type",
			msg:         &banktypes.MsgUpdateParams{},
			expectedErr: sdkerrors.ErrInvalidType,
		},
		{
			name: "invalid case: non-default evidence params",
			msg: &consensustypes.MsgUpdateParams{
				Authority: "authority",
				Block:     coretypes.DefaultConsensusParams().ToProto().Block,
				Evidence:  &tmproto.EvidenceParams{MaxAgeNumBlocks: 1, MaxAgeDuration: time.Hour, MaxBytes: 1000000},
				Validator: coretypes.DefaultConsensusParams().ToProto().Validator,
				Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
			},
			expectedErr: errors.Wrapf(sdkerrors.ErrUnauthorized, "invalid evidence parameters"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := consensusParamFilter(sdk.Context{}, tt.msg)
			if tt.expectedErr == nil {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.True(t, errors.IsOf(err, tt.expectedErr))
				require.Contains(t, err.Error(), tt.expectedErr.Error())
			}
		})
	}
}

// TestBankSendEnabledFilter checks that governance cannot change per-denom
// send-enabled flags through MsgSetSendEnabled.
func TestBankSendEnabledFilter(t *testing.T) {
	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	tests := []struct {
		name string
		msg  *banktypes.MsgSetSendEnabled
	}{
		{
			name: "disable utia",
			msg:  &banktypes.MsgSetSendEnabled{Authority: gov, SendEnabled: []*banktypes.SendEnabled{{Denom: params.BondDenom, Enabled: false}}},
		},
		{
			name: "enable another denom",
			msg:  &banktypes.MsgSetSendEnabled{Authority: gov, SendEnabled: []*banktypes.SendEnabled{{Denom: "atom", Enabled: true}}},
		},
		{
			name: "delete a denom entry",
			msg:  &banktypes.MsgSetSendEnabled{Authority: gov, UseDefaultFor: []string{params.BondDenom}},
		},
		{
			name: "empty",
			msg:  &banktypes.MsgSetSendEnabled{Authority: gov},
		},
	}

	decorator := ante.NewParamFilterDecorator((*App)(nil).GovParamFilters())
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := decorator.ValidateMsgs(sdk.Context{}, []sdk.Msg{tt.msg})
			require.ErrorIs(t, err, sdkerrors.ErrUnauthorized)
		})
	}
}

func TestConsensusParamFilterValidatorPubKeyTypes(t *testing.T) {
	ed25519Only := []string{coretypes.ABCIPubKeyTypeEd25519}
	withMlDsa := []string{coretypes.ABCIPubKeyTypeEd25519, coretypes.ABCIPubKeyTypeMlDsa65}
	tests := []struct {
		current     []string
		pubKeyTypes []string
		wantErr     bool
	}{
		{ed25519Only, ed25519Only, false},
		{ed25519Only, withMlDsa, false},
		{withMlDsa, withMlDsa, false},
		// Removing ML-DSA-65 would halt the chain once a validator uses it.
		{withMlDsa, ed25519Only, true},
		{ed25519Only, []string{coretypes.ABCIPubKeyTypeMlDsa65}, true},
		{ed25519Only, []string{coretypes.ABCIPubKeyTypeMlDsa65, coretypes.ABCIPubKeyTypeEd25519}, true},
		{ed25519Only, nil, true},
	}
	for _, tt := range tests {
		ctx := sdk.Context{}.WithConsensusParams(tmproto.ConsensusParams{
			Validator: &tmproto.ValidatorParams{PubKeyTypes: tt.current},
		})
		msg := &consensustypes.MsgUpdateParams{
			Authority: "authority",
			Block:     coretypes.DefaultConsensusParams().ToProto().Block,
			Evidence:  EvidenceParams(),
			Validator: &tmproto.ValidatorParams{PubKeyTypes: tt.pubKeyTypes},
			Abci:      coretypes.DefaultConsensusParams().ToProto().Abci,
		}
		err := consensusParamFilter(ctx, msg)
		if tt.wantErr {
			require.ErrorIs(t, err, sdkerrors.ErrUnauthorized, "%v -> %v", tt.current, tt.pubKeyTypes)
		} else {
			require.NoError(t, err, "%v -> %v", tt.current, tt.pubKeyTypes)
		}
	}
}

func TestCheckBlockMaxBytesFloorMatchesCore(t *testing.T) {
	const vals = 100
	evidenceBytes := EvidenceParams().MaxBytes
	// MaxDataBytes(m) is m minus the floor.
	floor := int64(1<<30) - coretypes.MaxDataBytes(1<<30, evidenceBytes, vals)

	require.NoError(t, checkBlockMaxBytesFloor(floor, evidenceBytes, vals))
	require.NotPanics(t, func() { coretypes.MaxDataBytes(floor, evidenceBytes, vals) })
	require.ErrorIs(t, checkBlockMaxBytesFloor(floor-1, evidenceBytes, vals), sdkerrors.ErrUnauthorized)
	require.Panics(t, func() { coretypes.MaxDataBytes(floor-1, evidenceBytes, vals) })
	require.NoError(t, checkBlockMaxBytesFloor(-1, evidenceBytes, vals))
}

func TestStakingParamFilterMaxValidatorsFloor(t *testing.T) {
	const vals = 100
	evidence := EvidenceParams()
	floor := int64(1<<30) - coretypes.MaxDataBytes(1<<30, evidence.MaxBytes, vals)
	ctx := sdk.Context{}.WithConsensusParams(tmproto.ConsensusParams{
		Block:    &tmproto.BlockParams{MaxBytes: floor},
		Evidence: evidence,
	})
	msg := func(maxValidators uint32) *stakingtypes.MsgUpdateParams {
		return &stakingtypes.MsgUpdateParams{Params: stakingtypes.Params{
			BondDenom:     params.BondDenom,
			UnbondingTime: appconsts.GetUnbondingTime("", 0),
			MaxValidators: maxValidators,
		}}
	}
	require.NoError(t, stakingParamFilter(ctx, msg(vals)))
	require.ErrorIs(t, stakingParamFilter(ctx, msg(vals+1)), sdkerrors.ErrUnauthorized)
}
