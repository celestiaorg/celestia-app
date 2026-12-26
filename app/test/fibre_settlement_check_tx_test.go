package app_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
)

// fibreSettlementEnv is a chain with two accounts that each own an escrow with
// a balance of two payments.
type fibreSettlementEnv struct {
	app      *app.App
	accounts []string
	addrs    []sdk.AccAddress
	signers  []*user.Signer
}

func newFibreSettlementEnv(t *testing.T) *fibreSettlementEnv {
	t.Helper()
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	commitBlock(t, testApp)
	env := &fibreSettlementEnv{app: testApp, accounts: accounts}
	for _, account := range accounts {
		addr := testfactory.GetAddress(kr, account)
		env.addrs = append(env.addrs, addr)
		seedFibreEscrow(t, testApp, addr, 2*fibretypes.PaymentAmount(100).Amount.Int64())
	}
	commitBlock(t, testApp)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)
	env.signers = []*user.Signer{newSigner(0), newSigner(1)}
	return env
}

// tx signs msg with account i's next sequence.
func (e *fibreSettlementEnv) tx(t *testing.T, i int, msg sdk.Msg) []byte {
	t.Helper()
	tx, _, err := e.signers[i].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(1_000_000), user.SetFee(4_000))
	require.NoError(t, err)
	require.NoError(t, e.signers[i].IncrementSequence(e.accounts[i]))
	return tx
}

func (e *fibreSettlementEnv) pff(t *testing.T, i int, gasLimit uint64) []byte {
	t.Helper()
	return newSignedPayForFibreTxWithOpts(t, e.signers[i], e.accounts[i], true, user.SetGasLimit(gasLimit), user.SetFee(4_000))
}

func (e *fibreSettlementEnv) prepare(t *testing.T, txs ...[]byte) *abci.ResponsePrepareProposal {
	t.Helper()
	resp, err := e.app.PrepareProposal(&abci.RequestPrepareProposal{Txs: txs, Height: e.app.LastBlockHeight() + 1, Time: time.Now()})
	require.NoError(t, err)
	return resp
}

// minGasLimit returns the lowest gas limit in a range of equally sized txs for
// which accepts returns true. It fails the test if there is none.
func minGasLimit(t *testing.T, accepts func(gasLimit uint64) bool) uint64 {
	t.Helper()
	lo, hi := uint64(50_000), uint64(1_000_000)
	require.True(t, accepts(hi), "gas limit %d is not accepted", hi)
	for lo < hi {
		mid := (lo + hi) / 2
		if accepts(mid) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// TestPayForFibreGasLimitCoversSettlement checks the lowest gas limit that each
// phase accepts: one that CheckTx accepts is kept by PrepareProposal and settles
// in FinalizeBlock.
func TestPayForFibreGasLimitCoversSettlement(t *testing.T) {
	for _, withdrawals := range []int64{0, 5} {
		t.Run(fmt.Sprintf("%d pending withdrawals", withdrawals), func(t *testing.T) {
			env := newFibreSettlementEnv(t)
			// The withdrawals lock the whole balance, so settlement reduces them all.
			locked := int64(0)
			for i := range withdrawals {
				amount := int64(1)
				if i == withdrawals-1 {
					amount = 2*fibretypes.PaymentAmount(100).Amount.Int64() - locked
				}
				locked += amount
				msg := &fibretypes.MsgRequestWithdrawal{Signer: env.addrs[0].String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, amount)}
				res := commitBlock(t, env.app, env.tx(t, 0, msg)).TxResults[0]
				require.True(t, res.IsOK(), res.Log)
			}

			prepareMin := minGasLimit(t, func(gasLimit uint64) bool {
				return len(env.prepare(t, env.pff(t, 0, gasLimit)).Txs) == 1
			})
			// CheckTx changes the check state of the tx it accepts, so check each limit
			// on a rebuilt check state.
			checkMin := minGasLimit(t, func(gasLimit uint64) bool {
				commitBlock(t, env.app)
				resp, err := env.app.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: env.pff(t, 0, gasLimit)})
				require.NoError(t, err)
				return resp.IsOK()
			})
			require.GreaterOrEqual(t, checkMin, prepareMin, "CheckTx accepts a gas limit that PrepareProposal drops")

			res := commitBlock(t, env.app, env.pff(t, 0, checkMin)).TxResults[0]
			require.True(t, res.IsOK(), res.Log)
			t.Logf("PrepareProposal keeps from %d, CheckTx accepts from %d, FinalizeBlock used %d", prepareMin, checkMin, res.GasUsed)
		})
	}
}

// TestSimulatedPayForFibreGasPassesCheckTx checks that CheckTx accepts a tx
// whose gas limit is the gas that its simulation reports.
func TestSimulatedPayForFibreGasPassesCheckTx(t *testing.T) {
	env := newFibreSettlementEnv(t)
	gasInfo, _, err := env.app.Simulate(env.pff(t, 0, 1_000_000))
	require.NoError(t, err)

	resp, err := env.app.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: env.pff(t, 0, gasInfo.GasUsed)})
	require.NoError(t, err)
	require.True(t, resp.IsOK(), resp.Log)
}

// TestRecheckRequiresSettlementGas checks that a tx leaves the mempool once a
// new pending withdrawal raises its settlement gas above its gas limit.
func TestRecheckRequiresSettlementGas(t *testing.T) {
	env := newFibreSettlementEnv(t)
	owner, payer := 0, 1
	// The payer submits a promise that pays from the owner's escrow, so the
	// owner's next tx does not change the sequence of the pay-for-fibre tx.
	pff := func(gasLimit uint64) []byte {
		raw := env.pff(t, owner, 1_000_000)
		enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
		decoded, err := enc.TxConfig.TxDecoder()(raw)
		require.NoError(t, err)
		msg := decoded.GetMsgs()[0].(*fibretypes.MsgPayForFibre)
		msg.Signer = env.addrs[payer].String()
		tx, _, err := env.signers[payer].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(gasLimit), user.SetFee(4_000))
		require.NoError(t, err)
		return tx
	}
	check := func(checkType abci.CheckTxType, tx []byte) *abci.ResponseCheckTx {
		resp, err := env.app.CheckTx(&abci.RequestCheckTx{Type: checkType, Tx: tx})
		require.NoError(t, err)
		return resp
	}
	checkMin := minGasLimit(t, func(gasLimit uint64) bool {
		commitBlock(t, env.app)
		return check(abci.CheckTxType_New, pff(gasLimit)).IsOK()
	})
	commitBlock(t, env.app)
	// The margin covers balances that other txs change, but not a withdrawal.
	tx := pff(checkMin + 2_000)
	require.True(t, check(abci.CheckTxType_New, tx).IsOK())
	commitBlock(t, env.app)
	require.True(t, check(abci.CheckTxType_Recheck, tx).IsOK())

	// The whole balance is locked, so settlement also reduces the withdrawal.
	withdrawal := env.tx(t, owner, &fibretypes.MsgRequestWithdrawal{Signer: env.addrs[owner].String(), Amount: sdk.NewCoin(appconsts.BondDenom, fibretypes.PaymentAmount(100).Amount.MulRaw(2))})
	require.True(t, commitBlock(t, env.app, withdrawal).TxResults[0].IsOK())
	require.False(t, check(abci.CheckTxType_Recheck, tx).IsOK())
}
