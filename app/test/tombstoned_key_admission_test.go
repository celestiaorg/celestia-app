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
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestTombstonedKeyAdmission checks the mempool and proposal policy for a
// MsgCreateValidator on a tombstoned consensus key. A block that holds one stays
// valid and executes.
func TestTombstonedKeyAdmission(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)

	tombstonedKey, unusedKey := ed25519.GenPrivKey().PubKey(), ed25519.GenPrivKey().PubKey()
	consAddr := sdk.ConsAddress(tombstonedKey.Address())
	info := slashingtypes.NewValidatorSigningInfo(consAddr, 1, 0, time.Unix(0, 0), true, 0)
	require.NoError(t, testApp.SlashingKeeper.SetValidatorSigningInfo(uncachedContext(testApp), consAddr, info))
	commitBlock(t, testApp)

	infos := queryAccountInfo(testApp, accounts, kr)
	createTx := func(i int, key *ed25519.PubKey) []byte {
		signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[i], infos[i].AccountNum, infos[i].Sequence))
		require.NoError(t, err)
		msg, err := stakingtypes.NewMsgCreateValidator(
			sdk.ValAddress(testfactory.GetAddress(kr, accounts[i])).String(), key,
			sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000), stakingtypes.NewDescription("validator", "", "", "", ""),
			stakingtypes.NewCommissionRates(math.LegacyNewDecWithPrec(20, 2), math.LegacyNewDecWithPrec(20, 2), math.LegacyNewDecWithPrec(1, 2)), math.OneInt())
		require.NoError(t, err)
		tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(1e6, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}
	tombstonedTx := createTx(0, tombstonedKey.(*ed25519.PubKey))
	unusedTx := createTx(1, unusedKey.(*ed25519.PubKey))
	blockTxs := [][]byte{tombstonedTx, unusedTx}

	for _, checkType := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
		resp, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: tombstonedTx, Type: checkType})
		require.NoError(t, err)
		require.Equal(t, slashingtypes.ErrValidatorTombstoned.Codespace(), resp.Codespace, resp.Log)
		require.Equal(t, slashingtypes.ErrValidatorTombstoned.ABCICode(), resp.Code, resp.Log)
	}
	check, err := testApp.CheckTx(&abci.RequestCheckTx{Tx: unusedTx, Type: abci.CheckTxType_New})
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, check.Code, check.Log)

	height := testApp.LastBlockHeight() + 1
	prepared, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{Txs: blockTxs, Height: height, Time: time.Now()})
	require.NoError(t, err)
	require.Equal(t, [][]byte{unusedTx}, prepared.Txs)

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
