package app_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	abci "github.com/cometbft/cometbft/abci/types"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/stretchr/testify/require"
)

// TestCheckTxRejectsZkismMessages checks that a tx carrying a message of the
// removed x/zkism module is rejected with an error and no panic, also inside
// MsgExec.
func TestCheckTxRejectsZkismMessages(t *testing.T) {
	testApp, _ := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), "a")

	zkismMsg := func(name string) *codectypes.Any {
		return &codectypes.Any{TypeUrl: "/celestia.zkism.v1." + name, Value: []byte{0x0a, 0x01, 0x01}}
	}
	exec := func(inner *codectypes.Any) *codectypes.Any {
		bz, err := (&txtypes.TxBody{Messages: []*codectypes.Any{inner}}).Marshal()
		require.NoError(t, err)
		// MsgExec{grantee = "", msgs = [inner]}: field 2 holds the Any, which
		// TxBody encodes the same way in its field 1.
		bz[0] = 0x12
		return &codectypes.Any{TypeUrl: "/cosmos.authz.v1beta1.MsgExec", Value: bz}
	}

	for name, msg := range map[string]*codectypes.Any{
		"create ISM":      zkismMsg("MsgCreateInterchainSecurityModule"),
		"submit messages": zkismMsg("MsgSubmitMessages"),
		"update ISM":      zkismMsg("MsgUpdateInterchainSecurityModule"),
		"verifying keys":  zkismMsg("MsgUpdateVerifyingKeys"),
		"inside MsgExec":  exec(zkismMsg("MsgSubmitMessages")),
	} {
		t.Run(name, func(t *testing.T) {
			body, err := (&txtypes.TxBody{Messages: []*codectypes.Any{msg}}).Marshal()
			require.NoError(t, err)
			authInfo, err := (&txtypes.AuthInfo{Fee: &txtypes.Fee{GasLimit: 100_000}}).Marshal()
			require.NoError(t, err)
			rawTx, err := (&txtypes.TxRaw{BodyBytes: body, AuthInfoBytes: authInfo, Signatures: [][]byte{{}}}).Marshal()
			require.NoError(t, err)

			for _, checkType := range []abci.CheckTxType{abci.CheckTxType_New, abci.CheckTxType_Recheck} {
				var resp *abci.ResponseCheckTx
				require.NotPanics(t, func() {
					resp, err = testApp.CheckTx(&abci.RequestCheckTx{Type: checkType, Tx: rawTx})
				})
				// An undecodable tx gives an error, like any other malformed tx.
				require.ErrorContains(t, err, "unable to resolve type URL /celestia.zkism.v1.")
				require.NotEqual(t, abci.CodeTypeOK, resp.Code)
			}
		})
	}
}
