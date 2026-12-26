package app_test

import (
	"slices"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	govv1beta1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1beta1"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestVoterStakeAdmission checks the mempool and proposal policy for governance
// votes from accounts with less than 1 TIA of bonded stake. A block that holds
// one stays valid and executes.
func TestVoterStakeAdmission(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(7)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	address := func(i int) sdk.AccAddress { return testfactory.GetAddress(kr, accounts[i]) }

	// The last account has the minimum stake and the one before it has less.
	staker := len(accounts) - 1
	ctx := uncachedContext(testApp)
	validators, err := testApp.StakingKeeper.GetBondedValidatorsByPower(ctx)
	require.NoError(t, err)
	valAddr, err := sdk.ValAddressFromBech32(validators[0].GetOperator())
	require.NoError(t, err)
	for account, amount := range map[int]int64{staker: 1_000_000, staker - 1: 999_999} {
		validator, err := testApp.StakingKeeper.GetValidator(ctx, valAddr)
		require.NoError(t, err)
		_, err = testApp.StakingKeeper.Delegate(ctx, address(account), math.NewInt(amount), stakingtypes.Unbonded, validator, true)
		require.NoError(t, err)
	}
	proposal, err := testApp.GovKeeper.SubmitProposal(ctx, nil, "", "title", "summary", address(staker), false)
	require.NoError(t, err)
	require.NoError(t, testApp.GovKeeper.ActivateVotingPeriod(ctx, proposal))
	commitBlock(t, testApp)

	infos := queryAccountInfo(testApp, accounts, kr)
	createTx := func(i int, msg sdk.Msg) []byte {
		signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(1e6, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}
	exec := authz.NewMsgExec(address(4), []sdk.Msg{govv1.NewMsgVote(address(4), proposal.Id, govv1.OptionYes, "")})
	rejectedTxs := [][]byte{
		createTx(0, govv1.NewMsgVote(address(0), proposal.Id, govv1.OptionYes, "")),
		createTx(1, govv1.NewMsgVoteWeighted(address(1), proposal.Id, govv1.NewNonSplitVoteOption(govv1.OptionYes), "")),
		createTx(2, govv1beta1.NewMsgVote(address(2), proposal.Id, govv1beta1.OptionYes)),
		createTx(3, govv1beta1.NewMsgVoteWeighted(address(3), proposal.Id, govv1beta1.NewNonSplitVoteOption(govv1beta1.OptionYes))),
		createTx(4, &exec),
		createTx(5, govv1.NewMsgVote(address(5), proposal.Id, govv1.OptionYes, "")),
	}
	stakerTx := createTx(staker, govv1.NewMsgVote(address(staker), proposal.Id, govv1.OptionYes, ""))
	blockTxs := slices.Concat(rejectedTxs, [][]byte{stakerTx})

	for _, tx := range rejectedTxs {
		for _, checkType := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
			resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tx, Type: checkType})
			require.NoError(t, err)
			require.Equal(t, govtypes.ErrInvalidVote.Codespace(), resp.Codespace, resp.Log)
			require.Equal(t, govtypes.ErrInvalidVote.ABCICode(), resp.Code, resp.Log)
		}
	}
	check, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: stakerTx, Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, check.Code, check.Log)

	height := testApp.LastBlockHeight() + 1
	prepared, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Txs: blockTxs, Height: height, Time: time.Now()})
	require.NoError(t, err)
	require.Equal(t, [][]byte{stakerTx}, prepared.Txs)

	classifiedTxs, err := fibretypes.ClassifyTxs(blockTxs)
	require.NoError(t, err)
	dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
	require.NoError(t, err)
	squareSize, err := dataSquare.Size()
	require.NoError(t, err)
	processed, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
		Height: height, Time: time.Now(), Txs: blockTxs,
		DataRootHash: calculateNewDataHash(t, blockTxs), SquareSize: uint64(squareSize),
	})
	require.NoError(t, err)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processed.Status)

	for _, result := range commitBlock(t, testApp, blockTxs...).TxResults {
		require.Equal(t, abci.CodeTypeOK, result.Code, result.Log)
	}
}
