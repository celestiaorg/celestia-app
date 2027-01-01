package app_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// TestPendingWithdrawalsPolicy checks that CheckTx, recheck and PrepareProposal
// reject a withdrawal request from an escrow with MaxPendingWithdrawals pending
// withdrawals, and that ProcessProposal and FinalizeBlock still accept it.
func TestPendingWithdrawalsPolicy(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	commitBlock(t, testApp)
	owner := testfactory.GetAddress(kr, accounts[0])
	seedFibreEscrow(t, testApp, owner, 1_000)
	seedPending := func(count int) {
		ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: testApp.LastBlockHeight(), Time: time.Now()})
		pending := len(testApp.FibreKeeper.GetWithdrawalsBySigner(ctx, owner.String()))
		for i := pending; i < count; i++ {
			requested := time.Now().Add(-time.Duration(i+1) * time.Minute)
			testApp.FibreKeeper.SetWithdrawal(ctx, fibretypes.Withdrawal{
				Signer:             owner.String(),
				Amount:             sdk.NewInt64Coin(appconsts.BondDenom, 1),
				RequestedTimestamp: requested,
				AvailableTimestamp: requested.Add(24 * time.Hour),
			})
		}
		commitBlock(t, testApp)
	}
	signer := newSignerFactory(t, kr, enc.TxConfig, accounts, queryAccountInfo(testApp, accounts, kr))(0)
	msg := &fibretypes.MsgRequestWithdrawal{Signer: owner.String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1)}
	tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(4_000))
	require.NoError(t, err)

	check := func(checkType abci.CheckTxType) bool {
		resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: checkType, Tx: tx})
		require.NoError(t, err)
		return resp.IsOK()
	}
	proposed := func() int {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Txs: [][]byte{tx}, Height: testApp.LastBlockHeight() + 1, Time: time.Now()})
		require.NoError(t, err)
		return len(resp.Txs)
	}

	seedPending(fibretypes.MaxPendingWithdrawals - 1)
	require.Equal(t, 1, proposed())
	require.True(t, check(abci.CheckTxType_New))

	seedPending(fibretypes.MaxPendingWithdrawals)
	require.Zero(t, proposed())
	require.False(t, check(abci.CheckTxType_Recheck))
	require.False(t, check(abci.CheckTxType_New))

	resp, err := testApp.ProcessProposal(processProposalRequest(t, testApp, [][]byte{tx}))
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, resp.Status)
	res := commitBlock(t, testApp, tx).TxResults[0]
	require.True(t, res.IsOK(), res.Log)
}
