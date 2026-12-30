package app

import (
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
)

// validateNoGovZKISMMsgs returns an error if tx carries a MsgSubmitProposal
// that wraps a zkism message.
//
// The gov keeper calls ValidateBasic on every wrapped message without charging
// gas, and for MsgCreateInterchainSecurityModule that parses a Groth16
// verifying key. A proposal counts as one message against MaxSDKMessages, so
// that work is not bounded by the block's message budget.
//
// This is a local mempool and proposal policy, not a validity rule:
// ProcessProposal and FinalizeBlock still accept such a tx, so blocks built by
// nodes without this check stay valid. App version 12 rejects it in the ante
// handler.
func validateNoGovZKISMMsgs(tx sdk.Tx) error {
	for _, msg := range tx.GetMsgs() {
		proposal, ok := msg.(*govv1.MsgSubmitProposal)
		if !ok {
			continue
		}
		nested, err := proposal.GetMsgs()
		if err != nil {
			// The ante handler rejects undecodable inner messages.
			continue
		}
		for _, nestedMsg := range nested {
			switch nestedMsg.(type) {
			case *zkismtypes.MsgCreateInterchainSecurityModule,
				*zkismtypes.MsgUpdateInterchainSecurityModule,
				*zkismtypes.MsgSubmitMessages:
				return sdkerrors.ErrNotSupported.Wrapf("%s inside MsgSubmitProposal is not supported", sdk.MsgTypeURL(nestedMsg))
			}
		}
	}
	return nil
}
