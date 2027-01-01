package app

import (
	"fmt"

	storetypes "cosmossdk.io/store/types"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// escrowSet holds escrow addresses, keyed by their raw bytes.
type escrowSet map[string]struct{}

func addEscrows(set escrowSet, escrows []string) {
	for _, escrow := range escrows {
		set[escrow] = struct{}{}
	}
}

// timeoutCheck reports whether a timeout message changes its escrow. An error
// means the tx must not be in the block.
type timeoutCheck func(*fibretypes.MsgPaymentPromiseTimeout) (bool, error)

// timeoutCheck returns a timeoutCheck for a tx whose ante handler ran on ctx.
// A timeout on an escrow the block already changes counts without running.
// Otherwise it runs on a discarded branch, metered by a copy of the tx's gas
// meter: it counts if it succeeds, and the tx is invalid if it runs out of
// gas. FinalizeBlock runs it on the same escrow state, because any earlier
// change to that escrow counts, and the timeout is the only message of its tx.
func (app *App) timeoutCheck(ctx sdk.Context, changed escrowSet) timeoutCheck {
	return func(msg *fibretypes.MsgPaymentPromiseTimeout) (bool, error) {
		escrow, err := promiseEscrow(&msg.PaymentPromise)
		if err != nil {
			return false, err
		}
		if _, ok := changed[escrow]; ok {
			return true, nil
		}
		txMeter := ctx.GasMeter()
		if txMeter.IsPastLimit() {
			return false, fmt.Errorf("tx is out of gas")
		}
		meter := storetypes.NewGasMeter(txMeter.Limit())
		meter.ConsumeGas(txMeter.GasConsumed(), "ante")
		branch, _ := ctx.WithGasMeter(meter).CacheContext()
		err = app.runTimeout(branch, msg)
		if meter.IsPastLimit() {
			return false, fmt.Errorf("timeout runs out of gas")
		}
		return err == nil, nil
	}
}

// runTimeout runs a timeout message on ctx through the message router, as
// FinalizeBlock does. CheckTx runs it too, to reject what timeoutCheck drops.
func (app *App) runTimeout(ctx sdk.Context, msg *fibretypes.MsgPaymentPromiseTimeout) error {
	return runMsgs(ctx, []sdk.Msg{msg}, app.MsgServiceRouter())
}

// changedEscrows returns the escrows that tx's escrow messages change. A block
// must not change an escrow that one of its pay-for-fibre txs settles from:
// FinalizeBlock runs every message after every ante handler, so the proposal
// cannot know what such a change leaves for settlement.
//
// Anyone can send a timeout for any escrow, so a timeout counts only if
// timeoutChanges says so; without timeoutChanges every timeout counts.
func changedEscrows(tx sdk.Tx, timeoutChanges timeoutCheck) ([]string, error) {
	var escrows []string
	for _, msg := range tx.GetMsgs() {
		var (
			escrow string
			err    error
		)
		switch m := msg.(type) {
		case *fibretypes.MsgDepositToEscrow:
			escrow, err = bech32Escrow(m.Signer)
		case *fibretypes.MsgRequestWithdrawal:
			escrow, err = bech32Escrow(m.Signer)
		case *fibretypes.MsgPaymentPromiseTimeout:
			if timeoutChanges != nil {
				changes, checkErr := timeoutChanges(m)
				if checkErr != nil {
					return nil, checkErr
				}
				if !changes {
					continue
				}
			}
			escrow, err = promiseEscrow(&m.PaymentPromise)
		default:
			continue
		}
		if err != nil {
			return nil, err
		}
		escrows = append(escrows, escrow)
	}
	return escrows, nil
}

// promiseEscrow returns the escrow a payment promise pays from.
func promiseEscrow(pp *fibretypes.PaymentPromise) (string, error) {
	// Address panics on a key of the wrong size.
	if len(pp.SignerPublicKey.Key) != secp256k1.PubKeySize {
		return "", fmt.Errorf("payment promise signer key is %d bytes, want %d", len(pp.SignerPublicKey.Key), secp256k1.PubKeySize)
	}
	return string(pp.SignerPublicKey.Address()), nil
}

func bech32Escrow(signer string) (string, error) {
	addr, err := sdk.AccAddressFromBech32(signer)
	if err != nil {
		return "", fmt.Errorf("invalid escrow signer: %w", err)
	}
	return string(addr), nil
}

// blockEscrows tracks, for one block, the escrows its pay-for-fibre txs settle
// from and the escrows its other txs change.
type blockEscrows struct {
	settled escrowSet
	changed escrowSet
}

func newBlockEscrows() *blockEscrows {
	return &blockEscrows{settled: escrowSet{}, changed: escrowSet{}}
}

// admit reports whether tx settles from an escrow the block changes, or changes
// an escrow the block settles from. If not, it records the escrows of tx.
func (b *blockEscrows) admit(tx sdk.Tx, timeoutChanges timeoutCheck) (conflict bool, err error) {
	if pff := fibretypes.PayForFibreMsg(tx); pff != nil {
		escrow, err := promiseEscrow(&pff.PaymentPromise)
		if err != nil {
			return false, err
		}
		if _, ok := b.changed[escrow]; ok {
			return true, nil
		}
		b.settled[escrow] = struct{}{}
		return false, nil
	}
	escrows, err := changedEscrows(tx, timeoutChanges)
	if err != nil {
		return false, err
	}
	for _, escrow := range escrows {
		if _, ok := b.settled[escrow]; ok {
			return true, nil
		}
	}
	addEscrows(b.changed, escrows)
	return false, nil
}
