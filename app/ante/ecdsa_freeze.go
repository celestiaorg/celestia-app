package ante

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256r1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
)

// ECDSAFreezeKey is the x/circuit disable-list entry that turns the ECDSA
// freeze on. Governance trips it with MsgTripCircuitBreaker and lifts it with
// MsgResetCircuitBreaker. It is not a message type URL, so the circuit
// breaker decorator never matches it against a message.
const ECDSAFreezeKey = "celestia/freeze-ecdsa-signers"

// FreezeSwitch reads the x/circuit disable list.
type FreezeSwitch interface {
	IsAllowed(ctx context.Context, typeURL string) (bool, error)
}

// FreezeAccountKeeper loads the accounts of tx signers.
type FreezeAccountKeeper interface {
	GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
}

var _ sdk.AnteDecorator = ECDSAFreezeDecorator{}

// ECDSAFreezeDecorator rejects a tx that an ECDSA-only account signs while
// governance has tripped ECDSAFreezeKey, from app version
// appconsts.ECDSAFreezeAppVersion. It exempts no message: an attacker who can
// forge ECDSA signatures could forge any exempt tx, and its fee.
type ECDSAFreezeDecorator struct {
	freezeSwitch  FreezeSwitch
	accountKeeper FreezeAccountKeeper
}

func NewECDSAFreezeDecorator(freezeSwitch FreezeSwitch, accountKeeper FreezeAccountKeeper) ECDSAFreezeDecorator {
	return ECDSAFreezeDecorator{freezeSwitch: freezeSwitch, accountKeeper: accountKeeper}
}

func (d ECDSAFreezeDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	if ctx.ConsensusParams().Version.GetApp() < appconsts.ECDSAFreezeAppVersion {
		return next(ctx, tx, simulate)
	}
	frozen, err := d.isFrozen(ctx)
	if err != nil {
		return ctx, err
	}
	if !frozen {
		return next(ctx, tx, simulate)
	}

	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return ctx, errorsmod.Wrap(sdkerrors.ErrTxDecode, "invalid tx type")
	}
	signers, err := sigTx.GetSigners()
	if err != nil {
		return ctx, err
	}
	pubKeys, err := sigTx.GetPubKeys()
	if err != nil {
		return ctx, err
	}
	for i, signer := range signers {
		var pk cryptotypes.PubKey
		if acc := d.accountKeeper.GetAccount(ctx, signer); acc != nil {
			pk = acc.GetPubKey()
		}
		// SetPubKeyDecorator leaves an account without a key only when it
		// skips the signer, so fall back to the key in the signer info.
		if pk == nil && i < len(pubKeys) {
			pk = pubKeys[i]
		}
		if isECDSAOnly(pk) {
			return ctx, errorsmod.Wrapf(sdkerrors.ErrUnauthorized,
				"signer %s is frozen: governance froze accounts controlled only by ECDSA keys", sdk.AccAddress(signer))
		}
	}
	return next(ctx, tx, simulate)
}

// isFrozen reads the freeze switch on an infinite gas meter, so the switch
// does not change the gas of any tx while it is off.
func (d ECDSAFreezeDecorator) isFrozen(ctx sdk.Context) (bool, error) {
	allowed, err := d.freezeSwitch.IsAllowed(ctx.WithGasMeter(storetypes.NewInfiniteGasMeter()), ECDSAFreezeKey)
	if err != nil {
		return false, err
	}
	return !allowed, nil
}

// isECDSAOnly reports whether ECDSA (secp256k1 or secp256r1) keys alone can
// sign for pk. A multisig is ECDSA-only if its ECDSA-only members can meet its
// threshold. Unknown key types, such as post-quantum keys, are not.
func isECDSAOnly(pk cryptotypes.PubKey) bool {
	switch k := pk.(type) {
	case *secp256k1.PubKey, *secp256r1.PubKey:
		return true
	case *multisig.LegacyAminoPubKey:
		if k == nil {
			return false
		}
		// Read the members directly: GetPubKeys panics on a member that did
		// not unpack to a public key.
		var ecdsaMembers uint64
		for _, member := range k.PubKeys {
			if member == nil {
				continue
			}
			memberKey, ok := member.GetCachedValue().(cryptotypes.PubKey)
			if ok && isECDSAOnly(memberKey) {
				ecdsaMembers++
			}
		}
		return ecdsaMembers > 0 && ecdsaMembers >= uint64(k.Threshold)
	default:
		return false
	}
}
