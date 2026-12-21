package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	apperr "github.com/celestiaorg/celestia-app/v12/app/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/cosmos-sdk/x/auth/migrations/legacytx"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestTxDecodeAminoRejectsDeepAndLargeTxs checks that the TxDecodeAmino query
// rejects a tx that nests messages too deeply or is larger than MaxTxSize
// before amino decodes it. Amino copies the remaining bytes at each nesting
// level, so the memory it uses grows with depth times size.
func TestTxDecodeAminoRejectsDeepAndLargeTxs(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), testfactory.GenerateAccounts(1)...)
	testApp.RegisterTxService(client.Context{}.WithLegacyAmino(enc.Amino))
	addr := sdk.AccAddress(make([]byte, 20))
	send := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))

	// stdTx returns the amino bytes of a StdTx whose message is send wrapped
	// in execs levels of MsgExec.
	stdTx := func(execs int, memo string) []byte {
		var msg sdk.Msg = send
		for i := 0; i < execs; i++ {
			inner, err := codectypes.NewAnyWithValue(msg)
			require.NoError(t, err)
			msg = &authz.MsgExec{Grantee: addr.String(), Msgs: []*codectypes.Any{inner}}
		}
		bz, err := enc.Amino.Marshal(legacytx.StdTx{Msgs: []sdk.Msg{msg}, Memo: memo})
		require.NoError(t, err)
		return bz
	}
	query := func(aminoBinary []byte) *abci.ResponseQuery {
		data, err := (&txtypes.TxDecodeAminoRequest{AminoBinary: aminoBinary}).Marshal()
		require.NoError(t, err)
		res, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/cosmos.tx.v1beta1.Service/TxDecodeAmino", Data: data})
		require.NoError(t, err)
		return res
	}

	t.Run("a tx nested 2000 levels deep", func(t *testing.T) {
		res := query(stdTx(2000, ""))
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, "amino nesting depth exceeds")
	})

	t.Run("a tx larger than MaxTxSize", func(t *testing.T) {
		res := query(stdTx(0, strings.Repeat("m", appconsts.MaxTxSize)))
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, apperr.ErrTxExceedsMaxSize.Error())
	})

	// The protobuf decoder rejects Any values nested deeper than 10, so 9
	// MsgExec is the deepest nesting a valid tx can have.
	t.Run("a tx with nested MsgExec still decodes", func(t *testing.T) {
		for _, execs := range []int{0, 1, 9} {
			res := query(stdTx(execs, "memo"))
			require.Zero(t, res.Code, res.Log)
			var out txtypes.TxDecodeAminoResponse
			require.NoError(t, out.Unmarshal(res.Value))
			require.Equal(t, execs, strings.Count(out.AminoJson, "cosmos-sdk/MsgExec"))
		}
	})
}
