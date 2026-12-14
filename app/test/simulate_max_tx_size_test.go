package app_test

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	apperr "github.com/celestiaorg/celestia-app/v12/app/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	clienttypes "github.com/cosmos/ibc-go/v8/modules/core/02-client/types"
	solomachine "github.com/cosmos/ibc-go/v8/modules/light-clients/06-solomachine"
	"github.com/stretchr/testify/require"
)

// nestedSignatureData returns SignatureDescriptor.Data bytes that nest levels
// multisigs around one single signature. It builds the bytes from the
// outside in, so the cost is linear in levels.
func nestedSignatureData(levels int) []byte {
	varintLen := func(x int) int { return len(binary.AppendUvarint(nil, uint64(x))) }
	single := append([]byte{0x08, 0x01, 0x12, 64}, make([]byte, 64)...)
	inner := append([]byte{0x0a, byte(len(single))}, single...)
	dataSizes := make([]int, levels+1)
	multiSizes := make([]int, levels+1)
	dataSizes[0] = len(inner)
	for i := 1; i <= levels; i++ {
		multiSizes[i] = 1 + varintLen(dataSizes[i-1]) + dataSizes[i-1]
		dataSizes[i] = 1 + varintLen(multiSizes[i]) + multiSizes[i]
	}
	out := make([]byte, 0, dataSizes[levels])
	for i := levels; i >= 1; i-- {
		out = append(out, 0x12)
		out = binary.AppendUvarint(out, uint64(multiSizes[i]))
		out = append(out, 0x12)
		out = binary.AppendUvarint(out, uint64(dataSizes[i-1]))
	}
	return append(out, inner...)
}

// TestSimulateRejectsTxsLargerThanMaxTxSize checks that every simulate entry
// point rejects a tx larger than MaxTxSize before it runs. The tx creates a
// solo machine client and updates it with a signature nested 1.4 million
// levels deep. On app versions that allow solo machine clients, decoding that
// signature overflows the goroutine stack, which stops the process.
func TestSimulateRejectsTxsLargerThanMaxTxSize(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	testApp.RegisterTxService(client.Context{})
	infos := queryAccountInfo(testApp, accounts, kr)
	signer, err := user.NewSigner(kr, enc.TxConfig, testutil.ChainID, user.NewAccount(accounts[0], infos[0].AccountNum, infos[0].Sequence))
	require.NoError(t, err)
	addr := testfactory.GetAddress(kr, accounts[0]).String()

	createTx := func(levels int) []byte {
		pubKey, err := codectypes.NewAnyWithValue(secp256k1.GenPrivKey().PubKey())
		require.NoError(t, err)
		consensusState := &solomachine.ConsensusState{PublicKey: pubKey, Diversifier: "d", Timestamp: 1}
		create, err := clienttypes.NewMsgCreateClient(solomachine.NewClientState(1, consensusState), consensusState, addr)
		require.NoError(t, err)
		clientSequence := testApp.IBCKeeper.ClientKeeper.GetNextClientSequence(testApp.NewContext(true))
		header := &solomachine.Header{Timestamp: 2, Signature: nestedSignatureData(levels), NewPublicKey: pubKey, NewDiversifier: "d"}
		update, err := clienttypes.NewMsgUpdateClient(clienttypes.FormatClientIdentifier("06-solomachine", clientSequence), header, addr)
		require.NoError(t, err)
		tx, _, err := signer.CreateTx([]sdk.Msg{create, update}, user.SetGasLimitAndGasPrice(1_000_000, appconsts.DefaultMinGasPrice))
		require.NoError(t, err)
		return tx
	}

	simulateRequest := func(tx []byte) []byte {
		bz, err := (&txtypes.SimulateRequest{TxBytes: tx}).Marshal()
		require.NoError(t, err)
		return bz
	}

	deepTx := createTx(1_400_000)
	require.Greater(t, len(deepTx), appconsts.MaxTxSize)

	t.Run("app simulate query", func(t *testing.T) {
		res, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/app/simulate", Data: deepTx})
		require.NoError(t, err)
		require.Equal(t, apperr.ErrTxExceedsMaxSize.ABCICode(), res.Code, res.Log)
		require.Equal(t, apperr.AppErrorsCodespace, res.Codespace, res.Log)
	})

	t.Run("tx service simulate", func(t *testing.T) {
		res, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/cosmos.tx.v1beta1.Service/Simulate", Data: simulateRequest(deepTx)})
		require.NoError(t, err)
		// The tx service returns every simulate error as a gRPC status, so
		// the query code is not the app's code.
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, apperr.ErrTxExceedsMaxSize.Error())
	})

	t.Run("a tx within MaxTxSize still simulates", func(t *testing.T) {
		shallowTx := createTx(10)
		for _, query := range []*abci.RequestQuery{
			{Path: "/app/simulate", Data: shallowTx},
			{Path: "/cosmos.tx.v1beta1.Service/Simulate", Data: simulateRequest(shallowTx)},
		} {
			res, err := testApp.Query(context.Background(), query)
			require.NoError(t, err)
			// The tx reaches simulate. It then fails, because this app
			// version does not allow solo machine clients.
			require.NotContains(t, res.Log, apperr.ErrTxExceedsMaxSize.Error(), query.Path)
			require.Contains(t, res.Log, "06-solomachine", query.Path)
		}
	})
}
