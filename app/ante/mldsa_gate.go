package ante

import (
	"context"

	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
)

var _ sdk.AnteDecorator = MlDsaGateDecorator{}

// MlDsaAccountKeeper is what MlDsaGateDecorator needs from the account keeper.
type MlDsaAccountKeeper interface {
	GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI
}

// MlDsaParams reports whether governance has enabled ML-DSA-65 keys.
type MlDsaParams interface {
	IsMlDsa65Enabled(ctx sdk.Context) bool
}

// MlDsaGateDecorator rejects a tx with a signer that uses an ML-DSA-65 key,
// alone or in a multisig, while x/pqaccount has ML-DSA-65 keys disabled. It
// checks the key in the signer info and the key already in account state,
// because signature verification uses the stored key when there is one.
// Disabling the keys again freezes ML-DSA-65 accounts without losing funds.
type MlDsaGateDecorator struct {
	accountKeeper MlDsaAccountKeeper
	params        MlDsaParams
}

func NewMlDsaGateDecorator(accountKeeper MlDsaAccountKeeper, params MlDsaParams) MlDsaGateDecorator {
	return MlDsaGateDecorator{accountKeeper: accountKeeper, params: params}
}

func (d MlDsaGateDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	// Read state without charging gas, so the gate does not change the gas
	// of any tx. The work is one params read and one account read per
	// signer, which the tx size gas already bounds.
	unmetered := ctx.WithGasMeter(storetypes.NewInfiniteGasMeter())
	if d.params.IsMlDsa65Enabled(unmetered) {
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
	for i, pk := range pubKeys {
		if containsMlDsa65(pk) {
			return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey, "signer index %d: ML-DSA-65 keys are disabled", i)
		}
	}
	for i, signer := range signers {
		acc := d.accountKeeper.GetAccount(unmetered, signer)
		if acc != nil && containsMlDsa65(acc.GetPubKey()) {
			return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey, "signer index %d: ML-DSA-65 keys are disabled", i)
		}
	}
	return next(ctx, tx, simulate)
}

// containsMlDsa65 reports whether pk is an ML-DSA-65 key or a multisig with
// one at any depth. It reads multisig members as validatePubKeySize does, so
// a malformed multisig cannot make it panic; PubKeySizeDecorator rejects one.
func containsMlDsa65(pk cryptotypes.PubKey) bool {
	switch k := pk.(type) {
	case *mldsa65.PubKey:
		return true
	case *multisig.LegacyAminoPubKey:
		if k == nil {
			return false
		}
		for _, member := range k.PubKeys {
			if member == nil {
				continue
			}
			if memberKey, ok := member.GetCachedValue().(cryptotypes.PubKey); ok && containsMlDsa65(memberKey) {
				return true
			}
		}
	}
	return false
}
