package app_test

import (
	"os"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v11/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v11/test/util/testnode"
	fibretypes "github.com/celestiaorg/celestia-app/v11/x/fibre/types"
	zkismtypes "github.com/celestiaorg/celestia-app/v11/x/zkism/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	govv1 "github.com/cosmos/cosmos-sdk/x/gov/types/v1"
	"github.com/stretchr/testify/require"
)

// TestGovZKISMAdmission checks that a MsgSubmitProposal that wraps zkism
// messages is kept out of the mempool and out of proposals this node builds,
// while blocks that include one stay valid.
func TestGovZKISMAdmission(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(3)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	vkey, err := os.ReadFile("../../x/zkism/internal/testdata/groth16_vk.bin")
	require.NoError(t, err)

	createISM := func(creator string) *zkismtypes.MsgCreateInterchainSecurityModule {
		return &zkismtypes.MsgCreateInterchainSecurityModule{
			Creator:             creator,
			State:               make([]byte, 32),
			MerkleTreeAddress:   make([]byte, 32),
			Groth16Vkey:         vkey,
			StateTransitionVkey: make([]byte, 32),
			StateMembershipVkey: make([]byte, 32),
		}
	}
	govProposal := func(proposer sdk.AccAddress, inner ...sdk.Msg) []sdk.Msg {
		proposal, err := govv1.NewMsgSubmitProposal(inner, nil, proposer.String(), "", "title", "summary", false)
		require.NoError(t, err)
		return []sdk.Msg{proposal}
	}
	createTx := func(i int, msgs func(addr sdk.AccAddress) []sdk.Msg) []byte {
		s, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		tx, _, err := s.CreateTx(msgs(testfactory.GetAddress(kr, accounts[i])), user.SetGasLimitAndGasPrice(1e6, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}

	govTx := createTx(0, func(addr sdk.AccAddress) []sdk.Msg {
		return govProposal(addr, createISM(authtypes.NewModuleAddress(govtypes.ModuleName).String()))
	})
	directTx := createTx(1, func(addr sdk.AccAddress) []sdk.Msg {
		return []sdk.Msg{createISM(addr.String())}
	})
	sendTx := createTx(2, func(addr sdk.AccAddress) []sdk.Msg {
		return []sdk.Msg{banktypes.NewMsgSend(addr, testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10)))}
	})

	t.Run("CheckTx rejects a proposal with zkism messages", func(t *testing.T) {
		for _, typ := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
			resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: typ, Tx: govTx})
			require.NoError(t, err)
			require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), resp.Code, resp.Log)
		}
	})

	t.Run("CheckTx accepts a top-level zkism message", func(t *testing.T) {
		resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: directTx})
		require.NoError(t, err)
		require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
	})

	t.Run("PrepareProposal drops the proposal tx and keeps the rest", func(t *testing.T) {
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    [][]byte{govTx, directTx, sendTx},
			Height: testApp.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		require.Len(t, resp.Txs, 2)
		require.NotContains(t, resp.Txs, govTx)
	})

	blockTxs := [][]byte{govTx, sendTx}

	t.Run("ProcessProposal accepts a block with the proposal tx", func(t *testing.T) {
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
