package ante

import (
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

var _ sdk.AnteDecorator = KeyRotationDecorator{}

// EscrowKeeper reads fibre escrow accounts.
type EscrowKeeper interface {
	GetEscrowAccount(ctx sdk.Context, signer string) (fibretypes.EscrowAccount, bool)
}

// KeyRotationDecorator rejects MsgChangePubKey before
// appconsts.KeyRotationAppVersion, in a tx with other messages, and while the
// account's fibre escrow holds funds. Before that version it also rejects a
// payment promise with a signer address, which only an account that changed
// its key needs. NestedMsgDecorator rejects it inside a
// MsgExec or MsgSubmitProposal at every version.
//
// FinalizeBlock runs the ante handler of every tx in a block before any
// message, so a key change applies from the next block on. Proposals instead
// run the messages of a tx with a fibre escrow message right after its ante
// handler. A key change in such a tx would apply to later txs in proposals
// but not in FinalizeBlock, letting a proposal include txs that then pay no
// fee. Alone in its tx, it is never run in proposals.
//
// A payment promise must be signed by the account's current key, also when a
// validator settles it after a timeout. An account that changed its key with
// funds in escrow could leave the promises it made unpayable. Its owner must
// withdraw first: the withdrawal delay lets those promises settle, as it does
// for any withdrawal.
type KeyRotationDecorator struct {
	escrows EscrowKeeper
}

func NewKeyRotationDecorator(escrows EscrowKeeper) KeyRotationDecorator {
	return KeyRotationDecorator{escrows: escrows}
}

func (d KeyRotationDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	appVersion := ctx.ConsensusParams().Version.GetApp()
	for _, msg := range tx.GetMsgs() {
		if appVersion < appconsts.KeyRotationAppVersion && promiseSignerAddress(msg) != "" {
			return ctx, sdkerrors.ErrNotSupported.Wrapf("payment promise signer_address is not supported before app version %d (current %d)", appconsts.KeyRotationAppVersion, appVersion)
		}
		m, ok := msg.(*authtypes.MsgChangePubKey)
		if !ok {
			continue
		}
		if appVersion < appconsts.KeyRotationAppVersion {
			return ctx, sdkerrors.ErrNotSupported.Wrapf("MsgChangePubKey is not supported before app version %d (current %d)", appconsts.KeyRotationAppVersion, appVersion)
		}
		if n := len(tx.GetMsgs()); n != 1 {
			return ctx, sdkerrors.ErrInvalidRequest.Wrapf("MsgChangePubKey must be the only message in its tx, got %d messages", n)
		}
		addr, err := sdk.AccAddressFromBech32(m.Address)
		if err != nil {
			return ctx, sdkerrors.ErrInvalidAddress.Wrapf("invalid address: %s", err)
		}
		// Escrow accounts are keyed by the canonical address string.
		if escrow, found := d.escrows.GetEscrowAccount(ctx, addr.String()); found && escrow.Balance.IsPositive() {
			return ctx, sdkerrors.ErrInvalidRequest.Wrapf("account %s holds %s in fibre escrow; withdraw it before changing the public key", addr, escrow.Balance)
		}
	}
	return next(ctx, tx, simulate)
}

// promiseSignerAddress returns the signer address of the payment promise msg
// carries, if any.
func promiseSignerAddress(msg sdk.Msg) string {
	switch m := msg.(type) {
	case *fibretypes.MsgPayForFibre:
		return m.PaymentPromise.SignerAddress
	case *fibretypes.MsgPaymentPromiseTimeout:
		return m.PaymentPromise.SignerAddress
	}
	return ""
}
