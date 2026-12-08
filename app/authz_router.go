package app

import (
	"github.com/cosmos/cosmos-sdk/baseapp"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

// authzRouter is the message router x/authz sees. It hides MsgChangePubKey,
// so no grant for it can be created or executed: a grantee must never replace
// an account's key. A grant for it fails as it did before the message
// existed, with the message type reported as not existing.
type authzRouter struct {
	baseapp.MessageRouter
}

var changePubKeyTypeURL = sdk.MsgTypeURL(&authtypes.MsgChangePubKey{})

func (r authzRouter) Handler(msg sdk.Msg) baseapp.MsgServiceHandler {
	if _, ok := msg.(*authtypes.MsgChangePubKey); ok {
		return nil
	}
	return r.MessageRouter.Handler(msg)
}

func (r authzRouter) HandlerByTypeURL(typeURL string) baseapp.MsgServiceHandler {
	if typeURL == changePubKeyTypeURL {
		return nil
	}
	return r.MessageRouter.HandlerByTypeURL(typeURL)
}
