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

// timeoutCheck reports whether a timeout message passes its handler's checks.
type timeoutCheck func(*fibretypes.MsgPaymentPromiseTimeout) bool

// timeoutCheck returns a timeoutCheck that runs the timeout handler's checks
// against ctx. The checks only read state, and their gas is not charged.
func (app *App) timeoutCheck(ctx sdk.Context) timeoutCheck {
	ctx = ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	return func(msg *fibretypes.MsgPaymentPromiseTimeout) bool {
		_, err := app.FibreKeeper.ValidatePaymentPromiseTimeout(ctx, &msg.PaymentPromise)
		return err == nil
	}
}

// changedEscrows returns the escrows that tx's escrow messages change. A block
// must not change an escrow that one of its pay-for-fibre txs settles from:
// FinalizeBlock runs every message after every ante handler, so the proposal
// cannot know what such a change leaves for settlement.
//
// A timeout counts only if timeoutPasses accepts it. Anyone can send a timeout
// for any escrow, so a failing one must not hold back that escrow's
// settlements. A timeout that fails before the block's messages run can pass
// in FinalizeBlock only after a deposit to the same escrow, which counts.
func changedEscrows(tx sdk.Tx, timeoutPasses timeoutCheck) ([]string, error) {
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
			if timeoutPasses != nil && !timeoutPasses(m) {
				continue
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
func (b *blockEscrows) admit(tx sdk.Tx, timeoutPasses timeoutCheck) (conflict bool, err error) {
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
	escrows, err := changedEscrows(tx, timeoutPasses)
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
