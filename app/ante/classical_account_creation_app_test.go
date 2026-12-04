package ante_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestAppAnteHandlerRejectsNewClassicalAccount checks that the app's ante
// handler rejects a new secp256k1 account's first tx only from
// RejectNewClassicalAccountsVersion, and that the check runs before
// SetPubKeyDecorator stores the key.
func TestAppAnteHandlerRejectsNewClassicalAccount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appVersion uint64
		wantErr    bool
	}{
		{"current version allows", appconsts.Version, false},
		{"gate version rejects", appconsts.RejectNewClassicalAccountsVersion, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const name = "alice"
			testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), name)
			ctx := testApp.NewUncachedContext(false, cmtproto.Header{Height: 2, ChainID: testutil.ChainID})
			rec, err := kr.Key(name)
			require.NoError(t, err)
			addr, err := rec.GetAddress()
			require.NoError(t, err)
			acc := testApp.AccountKeeper.GetAccount(ctx, addr)
			require.NotNil(t, acc)
			require.Nil(t, acc.GetPubKey(), "genesis account must not have a key yet")

			signer, err := user.NewSigner(kr, testApp.GetEncodingConfig().TxConfig, testutil.ChainID, user.NewAccount(name, acc.GetAccountNumber(), acc.GetSequence()))
			require.NoError(t, err)
			msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
			_, tx, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(10_000))
			require.NoError(t, err)

			params := testApp.GetConsensusParams(ctx)
			params.Version = &cmtproto.VersionParams{App: tc.appVersion}
			ctx = ctx.WithConsensusParams(params)
			_, err = testApp.AnteHandler()(ctx, tx, false)
			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
				require.ErrorContains(t, err, "post-quantum")
				require.Nil(t, testApp.AccountKeeper.GetAccount(ctx, addr).GetPubKey())
				return
			}
			require.NoError(t, err)
		})
	}
}
