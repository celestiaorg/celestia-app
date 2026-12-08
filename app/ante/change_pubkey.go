package ante

import (
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

var _ sdk.AnteDecorator = ChangePubKeyDecorator{}

// ChangePubKeyDecorator rejects MsgChangePubKey before
// appconsts.KeyRotationAppVersion, and in a tx with other messages.
// NestedMsgDecorator rejects it inside a MsgExec or MsgSubmitProposal at every
// version.
//
// FinalizeBlock runs the ante handler of every tx in a block before any
// message, so a key change applies from the next block on. Proposals instead
// run the messages of a tx with a fibre escrow message right after its ante
// handler. A key change in such a tx would apply to later txs in proposals
// but not in FinalizeBlock, letting a proposal include txs that then pay no
// fee. Alone in its tx, it is never run in proposals.
type ChangePubKeyDecorator struct{}

func NewChangePubKeyDecorator() ChangePubKeyDecorator {
	return ChangePubKeyDecorator{}
}

func (ChangePubKeyDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	for _, msg := range tx.GetMsgs() {
		if _, ok := msg.(*authtypes.MsgChangePubKey); !ok {
			continue
		}
		if appVersion := ctx.ConsensusParams().Version.GetApp(); appVersion < appconsts.KeyRotationAppVersion {
			return ctx, sdkerrors.ErrNotSupported.Wrapf("MsgChangePubKey is not supported before app version %d (current %d)", appconsts.KeyRotationAppVersion, appVersion)
		}
		if n := len(tx.GetMsgs()); n != 1 {
			return ctx, sdkerrors.ErrInvalidRequest.Wrapf("MsgChangePubKey must be the only message in its tx, got %d messages", n)
		}
	}
	return next(ctx, tx, simulate)
}
