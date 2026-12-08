package app

import (
	"fmt"

	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

// keyRotationConflicts keeps a block from both changing an account's public
// key and touching that account's fibre escrow.
//
// FinalizeBlock runs every ante handler before any message, so a key change
// applies to later messages of its block but to no ante handler. Proposals run
// the ante handler of every tx but the messages of fibre txs only, so they
// never apply a key change. Fibre escrow state is where the two meet: the
// escrow check on a key change runs in ante, which proposals run after earlier
// fibre messages of the block, and a payment promise must be signed by the
// escrow account's current key when its message runs. With both in one block,
// a proposal and FinalizeBlock can disagree on whether a tx succeeds, letting a
// proposal include txs that then pay no fee or a payment that never settles.
// PrepareProposal drops the later of two such txs and ProcessProposal rejects
// a block holding both.
type keyRotationConflicts struct {
	rotating map[string]struct{}
	escrows  map[string]struct{}
}

func newKeyRotationConflicts() *keyRotationConflicts {
	return &keyRotationConflicts{rotating: map[string]struct{}{}, escrows: map[string]struct{}{}}
}

// check returns an error if tx changes the key of an account whose escrow an
// earlier tx touched, or touches the escrow of an account whose key an
// earlier tx changed.
func (c *keyRotationConflicts) check(tx sdk.Tx) error {
	rotating, escrows, err := keyRotationAccounts(tx)
	if err != nil {
		return err
	}
	for _, addr := range rotating {
		if _, ok := c.escrows[addr]; ok {
			return fmt.Errorf("account %s changes its public key after its fibre escrow was used in the same block", addr)
		}
	}
	for _, addr := range escrows {
		if _, ok := c.rotating[addr]; ok {
			return fmt.Errorf("fibre escrow of account %s is used after its public key changed in the same block", addr)
		}
	}
	return nil
}

// record adds the accounts of a tx that check accepted.
func (c *keyRotationConflicts) record(tx sdk.Tx) {
	rotating, escrows, _ := keyRotationAccounts(tx)
	for _, addr := range rotating {
		c.rotating[addr] = struct{}{}
	}
	for _, addr := range escrows {
		c.escrows[addr] = struct{}{}
	}
}

// keyRotationAccounts returns the accounts tx changes the key of and the
// accounts whose fibre escrow its messages use, as canonical bech32 strings.
func keyRotationAccounts(tx sdk.Tx) (rotating, escrows []string, err error) {
	for _, msg := range tx.GetMsgs() {
		var (
			addr      sdk.AccAddress
			isRotate  bool
			promise   *fibretypes.PaymentPromise
			addrError error
		)
		switch m := msg.(type) {
		case *authtypes.MsgChangePubKey:
			addr, addrError = sdk.AccAddressFromBech32(m.Address)
			isRotate = true
		case *fibretypes.MsgDepositToEscrow:
			addr, addrError = sdk.AccAddressFromBech32(m.Signer)
		case *fibretypes.MsgPayForFibre:
			promise = &m.PaymentPromise
		case *fibretypes.MsgPaymentPromiseTimeout:
			promise = &m.PaymentPromise
		default:
			continue
		}
		if promise != nil {
			// EscrowSigner derives the address from the key, which panics on
			// a key of the wrong length.
			if len(promise.SignerPublicKey.Key) != secp256k1.PubKeySize {
				return nil, nil, fmt.Errorf("payment promise signer key must be %d bytes", secp256k1.PubKeySize)
			}
			addr, addrError = promise.EscrowSigner()
		}
		if addrError != nil {
			return nil, nil, addrError
		}
		if isRotate {
			rotating = append(rotating, addr.String())
		} else {
			escrows = append(escrows, addr.String())
		}
	}
	return rotating, escrows, nil
}
