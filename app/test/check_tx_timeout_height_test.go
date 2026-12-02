package app_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/random"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// The earliest block that can include a tx is the one after the last committed
// block. CheckTx must reject a tx whose timeout height is lower than that
// height, since no block can include it.
func TestCheckTxRejectsTxThatTimesOutBeforeNextBlock(t *testing.T) {
	const (
		sendAccount = "send"
		blobAccount = "blob"
	)
	encodingConfig := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), sendAccount, blobAccount)

	newSigner := func(account string) *user.Signer {
		fetchedAcc := testutil.DirectQueryAccount(testApp, testfactory.GetAddress(kr, account))
		return createSigner(t, kr, account, encodingConfig.TxConfig, fetchedAcc.GetAccountNumber())
	}
	sendSigner := newSigner(sendAccount)
	blobSigner := newSigner(blobAccount)

	createSendTx := func(timeoutHeight uint64) []byte {
		addr := sendSigner.Account(sendAccount).Address()
		msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
		rawTx, _, err := sendSigner.CreateTx(
			[]sdk.Msg{msg},
			user.SetGasLimitAndGasPrice(200_000, appconsts.DefaultMinGasPrice),
			user.SetTimeoutHeight(timeoutHeight),
		)
		require.NoError(t, err)
		return rawTx
	}
	createBlobTx := func(timeoutHeight uint64) []byte {
		blobs := blobfactory.RandV0Blobs(random.New(), 100, 1)
		rawTx, _, err := blobSigner.CreatePayForBlobs(
			blobAccount,
			blobs,
			user.SetGasLimitAndGasPrice(1_000_000, appconsts.DefaultMinGasPrice),
			user.SetTimeoutHeight(timeoutHeight),
		)
		require.NoError(t, err)
		return rawTx
	}

	lastCommittedHeight := uint64(testApp.LastBlockHeight())
	nextHeight := lastCommittedHeight + 1

	testCases := []struct {
		name     string
		createTx func(timeoutHeight uint64) []byte
	}{
		{name: "sdk tx", createTx: createSendTx},
		{name: "blob tx", createTx: createBlobTx},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			expired := tc.createTx(lastCommittedHeight)
			resp, err := testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: expired})
			require.NoError(t, err)
			require.Equal(t, sdkerrors.ErrTxTimeoutHeight.ABCICode(), resp.Code, resp.Log)

			// The rejected tx did not use the sequence, so this tx can.
			valid := tc.createTx(nextHeight)
			resp, err = testApp.CheckTx(&abci.RequestCheckTx{Type: abci.CheckTxType_New, Tx: valid})
			require.NoError(t, err)
			require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
		})
	}
}
