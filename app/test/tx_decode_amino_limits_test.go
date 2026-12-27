package app_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	apperr "github.com/celestiaorg/celestia-app/v13/app/errors"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/client"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	kmultisig "github.com/cosmos/cosmos-sdk/crypto/keys/multisig"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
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
		for range execs {
			inner, err := codectypes.NewAnyWithValue(msg)
			require.NoError(t, err)
			msg = &authz.MsgExec{Grantee: addr.String(), Msgs: []*codectypes.Any{inner}}
		}
		bz, err := enc.Amino.Marshal(legacytx.StdTx{Msgs: []sdk.Msg{msg}, Memo: memo})
		require.NoError(t, err)
		return bz
	}
	// maxNesting is more than the nesting depth that TxDecodeAmino accepts.
	const maxNesting = 20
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

	t.Run("a tx with a deeply nested multisig public key", func(t *testing.T) {
		// StdSignature has no amino type prefix, and the public key is
		// long enough that its length takes three bytes.
		pubKey := secp256k1.GenPrivKey().PubKey()
		for range 2000 {
			pubKey = kmultisig.NewLegacyAminoPubKey(1, []cryptotypes.PubKey{pubKey})
		}
		bz, err := enc.Amino.Marshal(legacytx.StdTx{
			Msgs:       []sdk.Msg{send},
			Signatures: []legacytx.StdSignature{{PubKey: pubKey}}, //nolint:staticcheck // the amino StdTx still holds this deprecated type
		})
		require.NoError(t, err)
		res := query(bz)
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, "amino nesting depth exceeds")
	})

	// Amino does not decode the bytes of a memo, so a memo that reads as
	// nested values must not count as nesting.
	t.Run("a tx with a memo that reads as nested values still decodes", func(t *testing.T) {
		plain, prefixed := "", ""
		for range maxNesting {
			plain = "z" + string(rune(len(plain))) + plain
			prefixed = "typez" + string(rune(len(prefixed))) + prefixed
		}
		for _, memo := range []string{plain, prefixed} {
			require.Less(t, len(memo), 256)
			res := query(stdTx(0, memo))
			require.Zero(t, res.Code, res.Log)
		}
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

// TestTxEncodeAminoRejectsDeepAndLargeTxs checks that the TxEncodeAmino query
// rejects amino JSON that nests too deeply or is larger than MaxTxSize before
// amino decodes it.
func TestTxEncodeAminoRejectsDeepAndLargeTxs(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), testfactory.GenerateAccounts(1)...)
	testApp.RegisterTxService(client.Context{}.WithLegacyAmino(enc.Amino))
	addr := sdk.AccAddress(make([]byte, 20))
	send := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))

	// stdTxJSON returns the amino JSON of a StdTx whose message is send
	// wrapped in execs levels of MsgExec.
	stdTxJSON := func(execs int, memo string) string {
		bz, err := enc.Amino.MarshalJSON(legacytx.StdTx{Msgs: []sdk.Msg{send}})
		require.NoError(t, err)
		var tx struct {
			Value struct {
				Msg []json.RawMessage `json:"msg"`
			} `json:"value"`
		}
		require.NoError(t, json.Unmarshal(bz, &tx))
		msg := string(tx.Value.Msg[0])
		for range execs {
			msg = `{"type":"cosmos-sdk/MsgExec","value":{"grantee":"` + addr.String() + `","msgs":[` + msg + `]}}`
		}
		memoJSON, err := json.Marshal(memo)
		require.NoError(t, err)
		return `{"type":"cosmos-sdk/StdTx","value":{"msg":[` + msg + `],"fee":{"amount":[],"gas":"0"},"signatures":[],"memo":` + string(memoJSON) + `,"timeout_height":"0"}}`
	}
	query := func(aminoJSON string) *abci.ResponseQuery {
		data, err := (&txtypes.TxEncodeAminoRequest{AminoJson: aminoJSON}).Marshal()
		require.NoError(t, err)
		res, err := testApp.Query(context.Background(), &abci.RequestQuery{Path: "/cosmos.tx.v1beta1.Service/TxEncodeAmino", Data: data})
		require.NoError(t, err)
		return res
	}

	t.Run("a tx nested 2000 levels deep", func(t *testing.T) {
		res := query(stdTxJSON(2000, ""))
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, "amino JSON nesting depth exceeds")
	})

	t.Run("a tx larger than MaxTxSize", func(t *testing.T) {
		res := query(stdTxJSON(0, strings.Repeat("m", appconsts.MaxTxSize)))
		require.NotZero(t, res.Code)
		require.Contains(t, res.Log, apperr.ErrTxExceedsMaxSize.Error())
	})

	t.Run("a tx with nested MsgExec still encodes", func(t *testing.T) {
		for _, execs := range []int{0, 1, 9} {
			res := query(stdTxJSON(execs, "memo {[\"\\"))
			require.Zero(t, res.Code, res.Log)
			var out txtypes.TxEncodeAminoResponse
			require.NoError(t, out.Unmarshal(res.Value))
			require.NotEmpty(t, out.AminoBinary)
		}
	})
}
