package ante

import (
	"context"

	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

var _ sdk.AnteDecorator = TombstonedKeyDecorator{}

// SlashingKeeper reads whether a consensus address is tombstoned.
type SlashingKeeper interface {
	IsTombstoned(ctx context.Context, consAddr sdk.ConsAddress) bool
}

// TombstonedKeyDecorator rejects a MsgCreateValidator whose consensus key is
// tombstoned in CheckTx, recheck, simulation and PrepareProposal. It is mempool
// and proposal policy only, not a block validity rule.
type TombstonedKeyDecorator struct {
	slashingKeeper SlashingKeeper
}

// NewTombstonedKeyDecorator returns a new TombstonedKeyDecorator.
func NewTombstonedKeyDecorator(slashingKeeper SlashingKeeper) TombstonedKeyDecorator {
	return TombstonedKeyDecorator{slashingKeeper: slashingKeeper}
}

func (d TombstonedKeyDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	switch ctx.ExecMode() {
	case sdk.ExecModeCheck, sdk.ExecModeReCheck, sdk.ExecModeSimulate, sdk.ExecModePrepareProposal:
	default:
		return next(ctx, tx, simulate)
	}
	for _, msg := range tx.GetMsgs() {
		if err := d.checkMsg(ctx, msg); err != nil {
			return ctx, err
		}
		exec, ok := msg.(*authz.MsgExec)
		if !ok {
			continue
		}
		// NestedMsgDecorator rejects deeper nesting.
		nested, err := exec.GetMessages()
		if err != nil {
			return ctx, err
		}
		for _, nestedMsg := range nested {
			if err := d.checkMsg(ctx, nestedMsg); err != nil {
				return ctx, err
			}
		}
	}
	return next(ctx, tx, simulate)
}

func (d TombstonedKeyDecorator) checkMsg(ctx sdk.Context, msg sdk.Msg) error {
	create, ok := msg.(*stakingtypes.MsgCreateValidator)
	if !ok || create.Pubkey == nil {
		return nil
	}
	// Validators only use ed25519 keys. Address panics on a key of another length.
	pubKey, ok := create.Pubkey.GetCachedValue().(*ed25519.PubKey)
	if !ok || pubKey == nil || len(pubKey.Key) != ed25519.PubKeySize {
		return nil
	}
	consAddr := sdk.ConsAddress(pubKey.Address())
	if d.slashingKeeper.IsTombstoned(ctx, consAddr) {
		return slashingtypes.ErrValidatorTombstoned.Wrapf("consensus address %s cannot be used by a validator", consAddr)
	}
	return nil
}
