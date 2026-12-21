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
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/authz"
	distrtypes "github.com/cosmos/cosmos-sdk/x/distribution/types"
	"github.com/stretchr/testify/require"
)

// TestDepositDenomsAdmission checks that deposits of a denom other than utia
// into the community pool or a validator's rewards pool are kept out of the
// mempool and out of proposals this node builds, while blocks that include one
// stay valid.
func TestDepositDenomsAdmission(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(4)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)

	ctx := testApp.NewUncachedContext(false, cmtproto.Header{Height: testApp.LastBlockHeight()})
	vals, err := testApp.StakingKeeper.GetAllValidators(ctx)
	require.NoError(t, err)
	val := vals[0].OperatorAddress

	signer := func(i int) (*user.Signer, sdk.AccAddress) {
		s, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		return s, testfactory.GetAddress(kr, accounts[i])
	}
	createTx := func(s *user.Signer, msgs ...sdk.Msg) []byte {
		tx, _, err := s.CreateTx(msgs, user.SetGasLimitAndGasPrice(1e6, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}
	utia := sdk.NewCoins(sdk.NewCoin(appconsts.BondDenom, math.NewInt(10)))
	junk := sdk.NewCoins(sdk.NewCoin("ibc/0000000000000000000000000000000000000000000000000000000000000001", math.NewInt(10)))

	s0, addr0 := signer(0)
	junkDepositTx := createTx(s0, distrtypes.NewMsgDepositValidatorRewardsPool(addr0.String(), val, junk))

	s1, addr1 := signer(1)
	exec := authz.NewMsgExec(addr1, []sdk.Msg{distrtypes.NewMsgFundCommunityPool(junk, addr1.String())})
	junkFundExecTx := createTx(s1, &exec)

	s2, addr2 := signer(2)
	utiaDepositTx := createTx(s2, distrtypes.NewMsgDepositValidatorRewardsPool(addr2.String(), val, utia))

	s3, addr3 := signer(3)
	utiaFundTx := createTx(s3, distrtypes.NewMsgFundCommunityPool(utia, addr3.String()))

	t.Run("CheckTx rejects other denoms", func(t *testing.T) {
		for _, tx := range [][]byte{junkDepositTx, junkFundExecTx} {
			for _, typ := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
				resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tx, Type: typ})
				require.NoError(t, err)
				require.Equal(t, sdkerrors.ErrInvalidRequest.ABCICode(), resp.Code, resp.Log)
				require.Equal(t, sdkerrors.ErrInvalidRequest.Codespace(), resp.Codespace)
			}
		}
	})

	t.Run("CheckTx accepts utia", func(t *testing.T) {
		for _, tx := range [][]byte{utiaDepositTx, utiaFundTx} {
			resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tx, Type: abci.CheckTxType_New})
			require.NoError(t, err)
			require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
		}
	})

	t.Run("PrepareProposal drops other denoms", func(t *testing.T) {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    [][]byte{junkDepositTx, junkFundExecTx, utiaDepositTx, utiaFundTx},
			Height: testApp.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		require.Equal(t, [][]byte{utiaDepositTx, utiaFundTx}, resp.Txs)
	})

	t.Run("ProcessProposal accepts other denoms", func(t *testing.T) {
		blockTxs := [][]byte{junkDepositTx, junkFundExecTx, utiaDepositTx}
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
