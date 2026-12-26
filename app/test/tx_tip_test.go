package app_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/celestiaorg/go-square/v4"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestTxTip checks that a tx with an AuthInfo.tip is not admitted. A block that holds a tx with a tip is not valid.
func TestTxTip(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	info := queryAccountInfo(testApp, accounts, kr)[0]
	addr := testfactory.GetAddress(kr, accounts[0])

	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[0], info.AccountNum, info.Sequence))
	require.NoError(t, err)
	msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	tx, _, err := signer.WithSignMode(signing.SignMode_SIGN_MODE_LEGACY_AMINO_JSON).
		CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(200_000, appconsts.DefaultMinGasPrice))
	require.NoError(t, err)

	// withTip returns tx with tip added.
	withTip := func(tip *txtypes.Tip) []byte { //nolint:staticcheck // the deprecated field still decodes
		var raw txtypes.TxRaw
		require.NoError(t, raw.Unmarshal(tx))
		var authInfo txtypes.AuthInfo
		require.NoError(t, authInfo.Unmarshal(raw.AuthInfoBytes))
		authInfo.Tip = tip //nolint:staticcheck // the deprecated field still decodes
		raw.AuthInfoBytes, err = authInfo.Marshal()
		require.NoError(t, err)
		bz, err := raw.Marshal()
		require.NoError(t, err)
		return bz
	}
	tips := map[string]*txtypes.Tip{ //nolint:staticcheck // the deprecated field still decodes
		"empty tip": {},
		"tip":       {Amount: sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)), Tipper: addr.String()},
	}
	height := testApp.LastBlockHeight() + 1

	for name, tip := range tips {
		t.Run(name, func(t *testing.T) {
			tipTx := withTip(tip)
			for _, checkType := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
				resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tipTx, Type: checkType})
				require.NoError(t, err)
				require.Equal(t, sdkerrors.ErrNotSupported.ABCICode(), resp.Code, resp.Log)
			}

			prepared, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Txs: [][]byte{tipTx, tx}, Height: height, Time: time.Now()})
			require.NoError(t, err)
			require.Equal(t, [][]byte{tx}, prepared.Txs)

			blockTxs := [][]byte{tipTx}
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
			require.Equal(t, abci.ResponseProcessProposal_REJECT, processed.Status)
		})
	}

	resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tx, Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
}
