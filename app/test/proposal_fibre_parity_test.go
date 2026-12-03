package app_test

import (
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
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	"github.com/stretchr/testify/require"
)

// parityBlock is one block shape for TestProposalFibreParity.
type parityBlock struct {
	testApp   *app.App
	blockTime time.Time
	// txs are the candidate transactions in block order.
	txs [][]byte
	// wantKeptPFFs is how many pay-for-fibre txs PrepareProposal must keep.
	wantKeptPFFs int
}

// parityEnv holds what a block shape needs to build its transactions.
type parityEnv struct {
	testApp   *app.App
	blockTime time.Time
	// promiseTime is a creation time that is fresh and not expired at blockTime.
	promiseTime time.Time
	accounts    []string
	addresses   []sdk.AccAddress
	signers     []*user.Signer
	// payment is the escrow charge of one factory promise.
	payment sdk.Coin
}

const (
	parityTxFee      = 4_000
	parityTxGasLimit = 1_000_000
)

func newParityEnv(t *testing.T) *parityEnv {
	t.Helper()
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)

	// Commit one block first. The first block after genesis is not
	// representative: it has no last commit, so the distribution module
	// leaves the newly minted coins in the fee collector.
	blockTime := time.Now()
	addValidatorSigningInfos(t, testApp)
	commitBlockAt(t, testApp, blockTime.Add(-6*time.Second))
	env := &parityEnv{
		testApp:     testApp,
		blockTime:   blockTime,
		promiseTime: blockTime.Add(-time.Minute),
		accounts:    accounts,
		payment:     fibretypes.PaymentAmount(100),
	}
	for index, account := range accounts {
		env.addresses = append(env.addresses, testfactory.GetAddress(kr, account))
		env.signers = append(env.signers, newSigner(index))
	}
	return env
}

// signedTx signs msgs with the indexed account and advances its sequence.
func (env *parityEnv) signedTx(t *testing.T, index int, msgs ...sdk.Msg) []byte {
	t.Helper()
	txBytes, _, err := env.signers[index].CreateTx(msgs, user.SetGasLimit(parityTxGasLimit), user.SetFee(parityTxFee))
	require.NoError(t, err)
	require.NoError(t, env.signers[index].IncrementSequence(env.accounts[index]))
	return txBytes
}

// payForFibreTx builds a certified pay-for-fibre tx charged to the indexed
// account's escrow and advances the account's sequence.
func (env *parityEnv) payForFibreTx(t *testing.T, index int, creation time.Time, gasLimit uint64) []byte {
	t.Helper()
	txBytes := newSignedPayForFibreTxAt(t, env.signers[index], env.accounts[index], true, creation,
		user.SetGasLimit(gasLimit), user.SetFee(parityTxFee))
	require.NoError(t, env.signers[index].IncrementSequence(env.accounts[index]))
	return txBytes
}

func (env *parityEnv) bankBalance(index int) sdk.Coin {
	ctx := env.testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: env.testApp.LastBlockHeight()})
	return env.testApp.BankKeeper.GetBalance(ctx, env.addresses[index], appconsts.BondDenom)
}

func (env *parityEnv) block(wantKeptPFFs int, txs ...[]byte) parityBlock {
	return parityBlock{testApp: env.testApp, blockTime: env.blockTime, txs: txs, wantKeptPFFs: wantKeptPFFs}
}

// TestProposalFibreParity checks that a pay-for-fibre tx which PrepareProposal
// keeps and ProcessProposal accepts always settles in FinalizeBlock. A fibre
// tx that does not settle would still leave its system blob in the square.
func TestProposalFibreParity(t *testing.T) {
	shapes := []struct {
		name  string
		build func(t *testing.T) parityBlock
	}{
		{
			name: "funded escrow",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				seedFibreEscrow(t, env.testApp, env.addresses[0], env.payment.Amount.Int64())
				pff := env.payForFibreTx(t, 0, env.promiseTime, parityTxGasLimit)
				return env.block(1, pff)
			},
		},
		{
			name: "deposit in the same block, no escrow before",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				deposit := env.signedTx(t, 0, &fibretypes.MsgDepositToEscrow{Signer: env.addresses[0].String(), Amount: env.payment})
				pff := env.payForFibreTx(t, 0, env.promiseTime, parityTxGasLimit)
				return env.block(0, deposit, pff)
			},
		},
		{
			name: "bank send, then deposit in the same block, no escrow before",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				// Leave only the fees of the three txs in the bank balance.
				fees := sdk.NewInt64Coin(appconsts.BondDenom, 3*parityTxFee)
				send := env.signedTx(t, 0, banktypes.NewMsgSend(env.addresses[0], env.addresses[1], sdk.NewCoins(env.bankBalance(0).Sub(fees))))
				deposit := env.signedTx(t, 0, &fibretypes.MsgDepositToEscrow{Signer: env.addresses[0].String(), Amount: env.payment})
				pff := env.payForFibreTx(t, 0, env.promiseTime, parityTxGasLimit)
				return env.block(0, send, deposit, pff)
			},
		},
		{
			name: "deposit in the same block tops up an escrow that covers one of two",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				seedFibreEscrow(t, env.testApp, env.addresses[0], env.payment.Amount.Int64())
				deposit := env.signedTx(t, 0, &fibretypes.MsgDepositToEscrow{Signer: env.addresses[0].String(), Amount: env.payment})
				first := env.payForFibreTx(t, 0, env.promiseTime, parityTxGasLimit)
				second := env.payForFibreTx(t, 0, env.promiseTime.Add(time.Second), parityTxGasLimit)
				return env.block(1, deposit, first, second)
			},
		},
		{
			name: "timeout in the same block on an escrow that covers one payment",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				seedFibreEscrow(t, env.testApp, env.addresses[0], env.payment.Amount.Int64())
				timeout := newSignedPaymentPromiseTimeoutTx(t, env.signers[0], env.accounts[0], env.blockTime.Add(-2*time.Hour))
				require.NoError(t, env.signers[0].IncrementSequence(env.accounts[0]))
				pff := env.payForFibreTx(t, 0, env.promiseTime, parityTxGasLimit)
				return env.block(1, timeout, pff)
			},
		},
		{
			name: "withdrawal request in the same block, least gas the proposer keeps",
			build: func(t *testing.T) parityBlock {
				env := newParityEnv(t)
				seedFibreEscrow(t, env.testApp, env.addresses[0], env.payment.Amount.Int64())
				// The escrow owner requests the withdrawal and a second
				// account submits the pay-for-fibre, so the two txs do not
				// share a sequence.
				withdrawal := env.signedTx(t, 0, &fibretypes.MsgRequestWithdrawal{
					Signer: env.addresses[0].String(),
					Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1),
				})
				gasLimit := leastKeptPayForFibreGas(t, env, withdrawal)
				pff := payForFibreTxFromSubmitter(t, env, gasLimit)
				return env.block(1, withdrawal, pff)
			},
		},
	}

	for _, shape := range shapes {
		t.Run(shape.name+"/honest proposer", func(t *testing.T) {
			block := shape.build(t)

			prepared, err := block.testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    block.txs,
				Height: block.testApp.LastBlockHeight() + 1,
				Time:   block.blockTime,
			})
			require.NoError(t, err)
			require.Equal(t, block.wantKeptPFFs, countPayForFibreTxs(prepared.Txs), "pay-for-fibre txs kept by PrepareProposal")

			processed, err := block.testApp.ProcessProposal(processProposalRequestAt(t, block.testApp, prepared.Txs, block.blockTime))
			require.NoError(t, err)
			require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processed.Status, "ProcessProposal must accept the proposer's own block")

			requireEveryPayForFibreSettles(t, block, prepared.Txs)
		})

		t.Run(shape.name+"/proposer includes every tx", func(t *testing.T) {
			block := shape.build(t)

			processed, err := block.testApp.ProcessProposal(processProposalRequestAt(t, block.testApp, block.txs, block.blockTime))
			require.NoError(t, err)
			if processed.Status != abci.ResponseProcessProposal_ACCEPT {
				return
			}
			requireEveryPayForFibreSettles(t, block, block.txs)
		})
	}
}

// requireEveryPayForFibreSettles runs txs through FinalizeBlock and fails if a
// pay-for-fibre tx among them did not execute successfully.
func requireEveryPayForFibreSettles(t *testing.T, block parityBlock, txs [][]byte) {
	t.Helper()
	finalized, err := block.testApp.FinalizeBlock(testutil.WithBlockHash(&abci.RequestFinalizeBlock{
		Time:              block.blockTime,
		Height:            block.testApp.LastBlockHeight() + 1,
		Txs:               txs,
		DecidedLastCommit: abci.CommitInfo{Votes: lastCommitVotes(t, block.testApp)},
	}))
	require.NoError(t, err)
	require.Len(t, finalized.TxResults, len(txs))

	for index, txBytes := range txs {
		if !fibretypes.IsPayForFibreTx(txBytes) {
			continue
		}
		result := finalized.TxResults[index]
		require.Equal(t, abci.CodeTypeOK, result.Code,
			"pay-for-fibre tx %d is in the block but did not settle in FinalizeBlock: %s", index, result.Log)
	}
}

// addValidatorSigningInfos stores the slashing signing info of every bonded
// validator. Validators imported as bonded at genesis have none, and the
// slashing module needs it to process their votes.
func addValidatorSigningInfos(t *testing.T, testApp *app.App) {
	t.Helper()
	ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: testApp.LastBlockHeight()})
	validators, err := testApp.StakingKeeper.GetBondedValidatorsByPower(ctx)
	require.NoError(t, err)

	for _, validator := range validators {
		consAddrBytes, err := validator.GetConsAddr()
		require.NoError(t, err)
		consAddr := sdk.ConsAddress(consAddrBytes)
		signingInfo := slashingtypes.NewValidatorSigningInfo(consAddr, 0, 0, time.Unix(0, 0).UTC(), false, 0)
		require.NoError(t, testApp.SlashingKeeper.SetValidatorSigningInfo(ctx, consAddr, signingInfo))
	}
}

// lastCommitVotes returns a last commit signed by every bonded validator. As
// on a live chain, the distribution module then moves the fee collector
// balance out before the txs of the block run.
func lastCommitVotes(t *testing.T, testApp *app.App) []abci.VoteInfo {
	t.Helper()
	ctx := testApp.NewContext(true)
	validators, err := testApp.StakingKeeper.GetBondedValidatorsByPower(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, validators)

	votes := make([]abci.VoteInfo, 0, len(validators))
	for _, validator := range validators {
		consAddr, err := validator.GetConsAddr()
		require.NoError(t, err)
		votes = append(votes, abci.VoteInfo{
			Validator: abci.Validator{
				Address: consAddr,
				Power:   validator.GetConsensusPower(sdk.DefaultPowerReduction),
			},
			BlockIdFlag: cmtproto.BlockIDFlagCommit,
		})
	}
	return votes
}

func countPayForFibreTxs(txs [][]byte) int {
	count := 0
	for _, txBytes := range txs {
		if fibretypes.IsPayForFibreTx(txBytes) {
			count++
		}
	}
	return count
}

// payForFibreTxFromSubmitter builds a pay-for-fibre tx for a promise of
// account 0, submitted and paid for by account 1. It does not advance the
// submitter's sequence, so calls with different gas limits are alternatives.
func payForFibreTxFromSubmitter(t *testing.T, env *parityEnv, gasLimit uint64) []byte {
	t.Helper()
	const owner, submitter = 0, 1
	ownerTx := newSignedPayForFibreTxAt(t, env.signers[owner], env.accounts[owner], true, env.promiseTime)
	decoded, err := env.testApp.GetTxConfig().TxDecoder()(ownerTx)
	require.NoError(t, err)
	msg := fibretypes.PayForFibreMsg(decoded)
	require.NotNil(t, msg)
	msg.Signer = env.addresses[submitter].String()

	txBytes, _, err := env.signers[submitter].CreateTx([]sdk.Msg{msg}, user.SetGasLimit(gasLimit), user.SetFee(parityTxFee))
	require.NoError(t, err)
	return txBytes
}

// leastKeptPayForFibreGas returns the smallest gas limit with which
// PrepareProposal keeps the submitter's pay-for-fibre tx after leading.
func leastKeptPayForFibreGas(t *testing.T, env *parityEnv, leading ...[]byte) uint64 {
	t.Helper()
	isKept := func(gasLimit uint64) bool {
		pff := payForFibreTxFromSubmitter(t, env, gasLimit)
		candidates := append(append([][]byte{}, leading...), pff)
		prepared, err := env.testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    candidates,
			Height: env.testApp.LastBlockHeight() + 1,
			Time:   env.blockTime,
		})
		require.NoError(t, err)
		return countPayForFibreTxs(prepared.Txs) == 1
	}

	// Both bounds encode to the same varint width, so the tx size, and with
	// it the tx-size gas, does not change during the search.
	low, high := uint64(20_000), uint64(parityTxGasLimit)
	require.True(t, isKept(high), "the pay-for-fibre tx must be kept with a generous gas limit")
	for low < high {
		middle := (low + high) / 2
		if isKept(middle) {
			high = middle
		} else {
			low = middle + 1
		}
	}
	return low
}
