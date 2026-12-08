package ante

import (
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

var _ sdk.AnteDecorator = ChangePubKeyDecorator{}

// ChangePubKeyDecorator rejects MsgChangePubKey before
// appconsts.KeyRotationAppVersion. NestedMsgDecorator rejects it inside a
// MsgExec or MsgSubmitProposal at every version.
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
	}
	return next(ctx, tx, simulate)
}
