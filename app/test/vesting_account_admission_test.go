package app_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v11/test/util/testnode"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestVestingAccountAdmission checks the mempool and proposal policy for
// MsgCreateVestingAccount.
func TestVestingAccountAdmission(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)

	addr := func(i int) sdk.AccAddress { return testfactory.GetAddress(kr, accounts[i]) }
	createTx := func(i int, msg sdk.Msg) []byte {
		s, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		tx, _, err := s.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(1e6, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}
	coins := sdk.NewCoins(sdk.NewCoin(appconsts.BondDenom, math.NewInt(10)))
	create := func(i int) sdk.Msg {
		return vestingtypes.NewMsgCreateVestingAccount(addr(i), testnode.RandomAddress().(sdk.AccAddress), coins, 1, time.Now().Add(time.Hour).Unix(), true)
	}

	createVestingTx := createTx(0, create(0))
	exec := authz.NewMsgExec(addr(1), []sdk.Msg{create(1)})
	createVestingExecTx := createTx(1, &exec)
	sendTx := createTx(2, banktypes.NewMsgSend(addr(2), addr(0), coins))

	t.Run("CheckTx", func(t *testing.T) {
		for _, tx := range [][]byte{createVestingTx, createVestingExecTx} {
			for _, typ := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
				resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tx, Type: typ})
				require.NoError(t, err)
				require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), resp.Code, resp.Log)
			}
		}
		resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: sendTx, Type: abci.CheckTxType_New})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
	})

	t.Run("PrepareProposal", func(t *testing.T) {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    [][]byte{createVestingTx, createVestingExecTx, sendTx},
			Height: testApp.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		require.Equal(t, [][]byte{sendTx}, resp.Txs)
	})

	t.Run("ProcessProposal", func(t *testing.T) {
		blockTxs := [][]byte{createVestingTx, createVestingExecTx, sendTx}
		classifiedTxs, err := fibretypes.ClassifyTxs(blockTxs)
		require.NoError(t, err)
		dataSquare, err := square.Construct(classifiedTxs, appconsts.SquareSizeUpperBound, appconsts.SubtreeRootThreshold)
		require.NoError(t, err)
		squareSize, err := dataSquare.Size()
		require.NoError(t, err)

		resp, err := testApp.ProcessProposal(&abci.RequestProcessProposal{
			Height:       testApp.LastBlockHeight() + 1,
			Time:         time.Now(),
			Txs:          blockTxs,
			DataRootHash: calculateNewDataHash(t, blockTxs),
			SquareSize:   uint64(squareSize),
		})
		require.NoError(t, err)
		require.Equal(t, abci.ResponseProcessProposal_ACCEPT, resp.Status)
	})
}
