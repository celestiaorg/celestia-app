package app

import (
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
)

// validateNoGovZKISMMsgs returns an error if tx has a MsgSubmitProposal that
// wraps a zkism message. It is a mempool and proposal policy only, so blocks
// that include such a tx stay valid.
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
