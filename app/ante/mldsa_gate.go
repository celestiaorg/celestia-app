package ante

import (
	errorsmod "cosmossdk.io/errors"
	storetypes "cosmossdk.io/store/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
	authsigning "github.com/cosmos/cosmos-sdk/x/auth/signing"
	"github.com/cosmos/cosmos-sdk/x/authz"
	"github.com/cosmos/gogoproto/proto"
	protov2 "google.golang.org/protobuf/proto"
)

var _ sdk.AnteDecorator = MlDsaGateDecorator{}

// MlDsaParams reports whether governance has enabled ML-DSA-65 keys.
type MlDsaParams interface {
	IsMlDsa65Enabled(ctx sdk.Context) bool
}

// MsgSigners returns the signers of a message; the app codec implements it.
type MsgSigners interface {
	GetMsgV1Signers(msg proto.Message) ([][]byte, protov2.Message, error)
}

// MlDsaGateDecorator rejects a tx that an ML-DSA-65 key, alone or in a
// multisig, authorizes while x/pqaccount has ML-DSA-65 keys disabled. It
// checks the signers' keys in the signer infos and in account state, because
// signature verification uses the stored key when there is one. It also
// checks the stored keys of the fee granter and of the accounts whose
// messages a MsgExec runs, because an account's grants act for it without
// its signature. Disabling the keys again so freezes ML-DSA-65 accounts
// without losing funds.
type MlDsaGateDecorator struct {
	accountKeeper ante.AccountKeeper
	params        MlDsaParams
	msgSigners    MsgSigners
}

func NewMlDsaGateDecorator(accountKeeper ante.AccountKeeper, params MlDsaParams, msgSigners MsgSigners) MlDsaGateDecorator {
	return MlDsaGateDecorator{accountKeeper: accountKeeper, params: params, msgSigners: msgSigners}
}

func (d MlDsaGateDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	// Read state without charging gas, so the gate does not change the gas
	// of any tx. The work is one params read and one account read per
	// authorizing address, which the tx size gas already bounds.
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
	for i, pk := range pubKeys {
		if containsMlDsa65(pk) {
			return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey, "signer index %d: ML-DSA-65 keys are disabled", i)
		}
	}
	accounts, err := sigTx.GetSigners()
	if err != nil {
		return ctx, err
	}
	if feeTx, ok := tx.(sdk.FeeTx); ok && len(feeTx.FeeGranter()) > 0 {
		accounts = append(accounts, feeTx.FeeGranter())
	}
	// NestedMsgDecorator rejects a MsgExec inside a MsgExec or a proposal,
	// so only top-level ones can run a granter's messages.
	for _, msg := range sigTx.GetMsgs() {
		exec, ok := msg.(*authz.MsgExec)
		if !ok {
			continue
		}
		inner, err := exec.GetMessages()
		if err != nil {
			return ctx, err
		}
		for _, innerMsg := range inner {
			signers, _, err := d.msgSigners.GetMsgV1Signers(innerMsg)
			if err != nil {
				return ctx, err
			}
			accounts = append(accounts, signers...)
		}
	}
	for _, addr := range accounts {
		acc := d.accountKeeper.GetAccount(unmetered, addr)
		if acc != nil && containsMlDsa65(acc.GetPubKey()) {
			return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidPubKey, "account %s: ML-DSA-65 keys are disabled", sdk.AccAddress(addr))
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
