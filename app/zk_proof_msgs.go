package app

import (
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
)

// countZKProofMsgs counts the messages that verify a ZK proof or parse a
// verifying key, including those a MsgExec dispatches. The count is only used
// for mempool and proposal policy: ProcessProposal and FinalizeBlock do not
// limit it, so blocks built by nodes without this policy stay valid.
//
// It does not look inside ICA packets, because the ICA host does not allow
// zkism messages. See TestIcaAllowMessagesExcludeZKProofMsgs.
func countZKProofMsgs(msgs []sdk.Msg) int {
	count := 0
	for _, msg := range msgs {
		if exec, ok := msg.(*authz.MsgExec); ok {
			count += countExecZKProofMsgs(exec)
		} else if isZKProofMsg(msg) {
			count++
		}
		// Callers only compare the count against the limit.
		if count > appconsts.MaxZKProofMessages {
			return count
		}
	}
	return count
}

// countExecZKProofMsgs does not recurse into a nested MsgExec, for the reasons
// given on execFanout.
func countExecZKProofMsgs(exec *authz.MsgExec) int {
	nested, err := exec.GetMessages()
	if err != nil {
		// The ante handler rejects a tx with undecodable inner messages.
		return 0
	}
	count := 0
	for _, msg := range nested {
		if isZKProofMsg(msg) {
			count++
		}
	}
	return count
}

func isZKProofMsg(msg sdk.Msg) bool {
	switch msg.(type) {
	case *zkismtypes.MsgCreateInterchainSecurityModule,
		*zkismtypes.MsgUpdateInterchainSecurityModule,
		*zkismtypes.MsgSubmitMessages:
		return true
	default:
		return false
	}
}
