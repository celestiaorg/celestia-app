package ante

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256r1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
)

// AccountGetter returns the account at an address, or nil if there is none.
type AccountGetter interface {
	GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
}

var _ sdk.AnteDecorator = ClassicalAccountCreationDecorator{}

// ClassicalAccountCreationDecorator rejects, from app version
// appconsts.RejectNewClassicalAccountsVersion, a tx in which a signer with no
// public key on chain supplies a key that has only classical keys. Accounts
// that already have a public key, and multisigs with at least one
// non-classical member, are not affected. It must run before
// SetPubKeyDecorator, which stores the key.
type ClassicalAccountCreationDecorator struct {
	ak AccountGetter
}

func NewClassicalAccountCreationDecorator(ak AccountGetter) ClassicalAccountCreationDecorator {
	return ClassicalAccountCreationDecorator{ak: ak}
}

func (d ClassicalAccountCreationDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	// Genesis txs (block height 0) create the genesis validators' accounts.
	if ctx.ConsensusParams().Version.GetApp() < appconsts.RejectNewClassicalAccountsVersion || ctx.BlockHeight() == 0 {
		return next(ctx, tx, simulate)
	}
	sigTx, ok := tx.(authsigning.SigVerifiableTx)
	if !ok {
		return ctx, errorsmod.Wrap(sdkerrors.ErrTxDecode, "invalid tx type")
	}
	pubKeys, err := sigTx.GetPubKeys()
	if err != nil {
		return ctx, err
	}
	signers, err := sigTx.GetSigners()
	if err != nil {
		return ctx, err
	}
	// SetPubKeyDecorator reads the same accounts, metered, right after this
	// decorator, so these reads are unmetered to keep gas unchanged.
	unmetered := ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	for i, pk := range pubKeys {
		// A nil key is left for later decorators to reject. A simulation
		// built without a keybase carries an empty secp256k1 key whose real
		// type is unknown.
		if pk == nil || (simulate && isEmptySecp256k1(pk)) || !isClassicalOnly(pk) {
			continue
		}
		if i >= len(signers) {
			break
		}
		if acc := d.ak.GetAccount(unmetered, signers[i]); acc != nil && acc.GetPubKey() != nil {
			continue
		}
		return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey,
			"signer index %d: new accounts must use a post-quantum key, got only classical keys (%T)", i, pk)
	}
	return next(ctx, tx, simulate)
}

// isClassicalOnly reports whether pk has no post-quantum part: it is a
// secp256k1, secp256r1 or ed25519 key, or a multisig whose members are all
// classical-only. A multisig member that is not a public key counts as
// classical, so a malformed multisig is never treated as post-quantum.
func isClassicalOnly(pk cryptotypes.PubKey) bool {
	switch k := pk.(type) {
	case *secp256k1.PubKey, *secp256r1.PubKey, *ed25519.PubKey:
		return true
	case *multisig.LegacyAminoPubKey:
		if k == nil {
			return true
		}
		for _, member := range k.PubKeys {
			if member == nil {
				continue
			}
			memberKey, ok := member.GetCachedValue().(cryptotypes.PubKey)
			if ok && !isClassicalOnly(memberKey) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
