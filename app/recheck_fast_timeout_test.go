package app_test

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// TestFastRecheckSkipsTimeoutTxs checks that a timeout tx gets no fast recheck
// record: a replay would skip the gas check of its message, which runs on a
// branch at the end of the full ante.
func TestFastRecheckSkipsTimeoutTxs(t *testing.T) {
	e := newEqEnv(t, 71, 8)
	e.commitWithFees()
	msg := &fibretypes.MsgPaymentPromiseTimeout{Signer: e.addrs[0].String(), PaymentPromise: *e.newPromise(1)}
	require.NoError(t, e.signer.SetSequence(e.names[0], e.committedSeq(0)))
	raw, _, err := e.signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(1_000_000), user.SetFee(10_000))
	require.NoError(t, err)

	// A send from the same kind of account is recorded, so the app does record.
	send := e.sendTx(2, e.committedSeq(2), 3, math.OneInt(), user.SetGasLimit(200_000), user.SetFee(2_000))
	require.Equal(t, abci.CodeTypeOK, e.checkTx(e.fast, send, abci.CheckTxType_New).Code)
	require.Equal(t, 1, e.fast.FastRecheckRecords())

	resp := e.checkTx(e.fast, raw, abci.CheckTxType_New)
	require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
	require.Equal(t, 1, e.fast.FastRecheckRecords())
}
