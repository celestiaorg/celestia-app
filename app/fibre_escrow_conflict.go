package app

import (
	"fmt"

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

// changedEscrows returns the escrows that tx's escrow messages change. A block
// must not change an escrow that one of its pay-for-fibre txs settles from:
// FinalizeBlock runs every message after every ante handler, so the proposal
// cannot know what such a change leaves for settlement.
func changedEscrows(tx sdk.Tx) ([]string, error) {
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

// conflicts reports whether tx settles from an escrow the block changes, or
// changes an escrow the block settles from.
func (b *blockEscrows) conflicts(tx sdk.Tx) (bool, error) {
	if pff := fibretypes.PayForFibreMsg(tx); pff != nil {
		escrow, err := promiseEscrow(&pff.PaymentPromise)
		if err != nil {
			return false, err
		}
		_, ok := b.changed[escrow]
		return ok, nil
	}
	escrows, err := changedEscrows(tx)
	if err != nil {
		return false, err
	}
	for _, escrow := range escrows {
		if _, ok := b.settled[escrow]; ok {
			return true, nil
		}
	}
	return false, nil
}

// add records the escrows tx settles from or changes. Call it only after
// conflicts returned false without an error.
func (b *blockEscrows) add(tx sdk.Tx) {
	if pff := fibretypes.PayForFibreMsg(tx); pff != nil {
		if escrow, err := promiseEscrow(&pff.PaymentPromise); err == nil {
			b.settled[escrow] = struct{}{}
		}
		return
	}
	escrows, _ := changedEscrows(tx)
	addEscrows(b.changed, escrows)
}
