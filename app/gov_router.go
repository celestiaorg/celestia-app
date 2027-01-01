package app

import (
	"context"
	"fmt"

	errorsmod "cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v13/app/ante"
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	consensustypes "github.com/cosmos/cosmos-sdk/x/consensus/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

// govEndBlockKey marks the context of the x/gov EndBlocker.
type govEndBlockKey struct{}

// EndBlock runs the x/gov EndBlocker with a context that tells govMsgRouter
// to replace the errors of proposal messages.
func (m govModule) EndBlock(ctx context.Context) error {
	return m.AppModule.EndBlock(sdk.UnwrapSDKContext(ctx).WithValue(govEndBlockKey{}, true))
}

// govMsgRouter is the message router of the x/gov keeper. x/gov stores the
// text of a proposal message's error, or of its recovered panic, in
// Proposal.FailedReason. That text can hold Go-specific details (source
// file frames, pointer addresses), so in the EndBlocker the router replaces
// it with the error's ABCI codespace and code. Other callers, such as
// MsgSubmitProposal, see the original handler.
type govMsgRouter struct {
	baseapp.MessageRouter
	// checkBlockMaxBytesFloor runs after a proposal message updates consensus
	// or staking params.
	checkBlockMaxBytesFloor func(sdk.Context) error
}

// Handler implements baseapp.MessageRouter.
func (r govMsgRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	return govMsgHandler(r.MessageRouter.Handler(msg), r.checkBlockMaxBytesFloor)
}

// HandlerByTypeURL implements baseapp.MessageRouter.
func (r govMsgRouter) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	return govMsgHandler(r.MessageRouter.HandlerByTypeURL(typeURL), r.checkBlockMaxBytesFloor)
}

func govMsgHandler(handler baseapp.MsgServiceHandler, checkBlockMaxBytesFloor func(sdk.Context) error) baseapp.MsgServiceHandler {
	if handler == nil {
		return nil
	}
	return func(ctx sdk.Context, msg sdk.Msg) (res *sdk.Result, err error) {
		if ctx.Value(govEndBlockKey{}) == nil {
			return handler(ctx, msg)
		}
		// x/gov recovers a panic and stores its value as text. Recover it
		// here first so that only the panic code is stored.
		defer func() {
			if r := recover(); r != nil {
				res, err = nil, govMsgError{cause: errorsmod.ErrPanic}
			}
		}()
		// Revalidate queued proposals against the policy at execution, including
		// nested authz/proposal messages. A proposal checked at submission can
		// execute after the policy or the params it is checked against change,
		// for example one queued before the send-enabled filter existed, or one
		// that removes ML-DSA-65 after another enabled it.
		filter := ante.NewParamFilterDecorator(map[string]ante.ParamFilter{
			sdk.MsgTypeURL((*vestingtypes.MsgCreateVestingAccount)(nil)): createVestingAccountFilter,
			sdk.MsgTypeURL((*banktypes.MsgSetSendEnabled)(nil)):          bankSendEnabledFilter,
			sdk.MsgTypeURL((*stakingtypes.MsgUpdateParams)(nil)):         stakingParamFilter,
			sdk.MsgTypeURL((*consensustypes.MsgUpdateParams)(nil)):       consensusParamFilter,
		})
		if err := filter.ValidateMsgs(ctx, []sdk.Msg{msg}); err != nil {
			return nil, govMsgError{cause: err}
		}
		res, err = handler(ctx, msg)
		if err != nil {
			return nil, govMsgError{cause: err}
		}
		switch msg.(type) {
		case *consensustypes.MsgUpdateParams, *stakingtypes.MsgUpdateParams:
			// x/gov runs a proposal's messages in one cached context, so this
			// error discards the whole proposal.
			if err := checkBlockMaxBytesFloor(ctx); err != nil {
				return nil, govMsgError{cause: err}
			}
		}
		return res, nil
	}
}

// govMsgError keeps the cause of a proposal message error, so its ABCI code
// and errors.Is are unchanged, but its text has only the codespace and code.
type govMsgError struct {
	cause error
}

func (e govMsgError) Error() string {
	codespace, code, _ := errorsmod.ABCIInfo(e.cause, false)
	return fmt.Sprintf("proposal message failed: codespace %s, code %d", codespace, code)
}

func (e govMsgError) Cause() error { return e.cause }

func (e govMsgError) Unwrap() error { return e.cause }

// createVestingAccountFilter rejects every MsgCreateVestingAccount, because
// vesting accounts can only be created in genesis.
func createVestingAccountFilter(_ sdk.Context, msg sdk.Msg) error {
	return errorsmod.Wrapf(sdkerrors.ErrNotSupported, "%s is not supported", sdk.MsgTypeURL(msg))
}
