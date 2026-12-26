package app_test

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/app"
	"github.com/celestiaorg/celestia-app/v11/app/encoding"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v11/test/util"
	"github.com/celestiaorg/celestia-app/v11/test/util/testfactory"
	blobtypes "github.com/celestiaorg/celestia-app/v11/x/blob/types"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	solomachine "github.com/cosmos/ibc-go/v8/modules/light-clients/06-solomachine"
	"github.com/stretchr/testify/require"
)

// TestSimulateLimits checks that the simulate entry points apply the message
// limit of CheckTx, a limit on nesting and a limit on gas.
func TestSimulateLimits(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	testApp.RegisterTxService(client.Context{})
	owner := testfactory.GetAddress(kr, accounts[0])
	addr := owner.String()
	signer := newSignerFactory(t, kr, enc.TxConfig, accounts, queryAccountInfo(testApp, accounts, kr))(0)

	simulate := func(t *testing.T, msgs []sdk.Msg) []*abci.ResponseQuery {
		tx, _, err := signer.CreateTx(msgs)
		require.NoError(t, err)
		request, err := (&txtypes.SimulateRequest{TxBytes: tx}).Marshal()
		require.NoError(t, err)
		queries := []*abci.RequestQuery{
			{Path: "/app/simulate", Data: tx},
			{Path: "/cosmos.tx.v1beta1.Service/Simulate", Data: request},
		}
		responses := make([]*abci.ResponseQuery, 0, len(queries))
		for _, query := range queries {
			res, err := testApp.Query(context.Background(), query)
			require.NoError(t, err)
			responses = append(responses, res)
		}
		return responses
	}
	requireRejected := func(t *testing.T, msgs []sdk.Msg, log string) {
		for _, res := range simulate(t, msgs) {
			require.NotZero(t, res.Code)
			require.Contains(t, res.Log, log)
		}
	}
	sends := func(count int) []sdk.Msg {
		msgs := make([]sdk.Msg, count)
		for i := range msgs {
			msgs[i] = banktypes.NewMsgSend(owner, owner, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
		}
		return msgs
	}

	t.Run("message count", func(t *testing.T) {
		for _, res := range simulate(t, sends(appconsts.MaxSDKMessages)) {
			require.Zero(t, res.Code, res.Log)
		}
		requireRejected(t, sends(appconsts.MaxSDKMessages+1), "limit is")
		exec := authz.NewMsgExec(owner, sends(10))
		requireRejected(t, append(sends(appconsts.MaxSDKMessages-9), &exec), "limit is")
	})

	t.Run("nesting depth", func(t *testing.T) {
		header := &solomachine.Header{Timestamp: 2, Signature: nestedSignatureData(100), NewDiversifier: "d"}
		update, err := clienttypes.NewMsgUpdateClient("06-solomachine-0", header, addr)
		require.NoError(t, err)
		requireRejected(t, []sdk.Msg{update}, "nests messages deeper")
	})

	t.Run("gas", func(t *testing.T) {
		coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1))
		outputs := make([]banktypes.Output, 12_000)
		for i := range outputs {
			outputs[i] = banktypes.NewOutput(sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()), coins)
		}
		input := banktypes.NewInput(owner, coins.MulInt(math.NewInt(int64(len(outputs)))))
		requireRejected(t, []sdk.Msg{banktypes.NewMsgMultiSend(input, outputs)}, "out of gas")
	})

	t.Run("gas of blobs", func(t *testing.T) {
		const blobs = 25_000
		pfb := &blobtypes.MsgPayForBlobs{Signer: addr}
		namespace := share.MustNewV0Namespace([]byte("blobs")).Bytes()
		commitment := make([]byte, 32)
		for range blobs {
			pfb.Namespaces = append(pfb.Namespaces, namespace)
			pfb.BlobSizes = append(pfb.BlobSizes, 1)
			pfb.ShareCommitments = append(pfb.ShareCommitments, commitment)
			pfb.ShareVersions = append(pfb.ShareVersions, uint32(share.ShareVersionZero))
		}
		for _, res := range simulate(t, []sdk.Msg{pfb}) {
			require.Zero(t, res.Code, res.Log)
		}
		// Only a tx with no other message is a blob tx.
		pfb.BlobSizes[0] = 1 << 30
		requireRejected(t, []sdk.Msg{pfb, sends(1)[0]}, "not enough gas to pay for blobs")
	})
}
