package ante_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/hd"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestAppAnteHandlerRejectsNewClassicalAccount checks that, from
// RejectNewClassicalAccountsVersion, the app's ante handler rejects the first
// secp256k1 tx of an account created after the cutoff, lets an account that
// existed before the cutoff register its key, and runs before
// SetPubKeyDecorator stores the key.
func TestAppAnteHandlerRejectsNewClassicalAccount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		appVersion uint64
		// newAccount signs with an account created after the cutoff instead
		// of a genesis account.
		newAccount bool
		wantErr    bool
	}{
		{name: "current version allows new account", appVersion: appconsts.Version, newAccount: true},
		{name: "gate version allows genesis account", appVersion: appconsts.RejectNewClassicalAccountsVersion},
		{name: "gate version rejects new account", appVersion: appconsts.RejectNewClassicalAccountsVersion, newAccount: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const genesisName, newName = "alice", "bob"
			testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), genesisName)
			ctx := testApp.NewUncachedContext(false, cmtproto.Header{Height: 2, ChainID: testutil.ChainID})
			params := testApp.GetConsensusParams(ctx)
			params.Version = &cmtproto.VersionParams{App: tc.appVersion}
			ctx = ctx.WithConsensusParams(params)
			// Record the cutoff as the first block at the gate version does.
			_, err := testApp.PreBlocker(ctx, &abci.RequestFinalizeBlock{Height: 2, Header: &cmtproto.Header{ChainID: testutil.ChainID, Height: 2}})
			require.NoError(t, err)

			name := genesisName
			addr := keyAddress(t, kr, genesisName)
			if tc.newAccount {
				name = newName
				_, _, err := kr.NewMnemonic(newName, keyring.English, sdk.FullFundraiserPath, keyring.DefaultBIP39Passphrase, hd.Secp256k1)
				require.NoError(t, err)
				addr = keyAddress(t, kr, newName)
				coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000))
				require.NoError(t, testApp.BankKeeper.SendCoins(ctx, keyAddress(t, kr, genesisName), addr, coins))
			}
			acc := testApp.AccountKeeper.GetAccount(ctx, addr)
			require.NotNil(t, acc)
			require.Nil(t, acc.GetPubKey(), "account must not have a key yet")

			signer, err := user.NewSigner(kr, testApp.GetEncodingConfig().TxConfig, testutil.ChainID, user.NewAccount(name, acc.GetAccountNumber(), acc.GetSequence()))
			require.NoError(t, err)
			msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
			_, tx, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(200_000), user.SetFee(10_000))
			require.NoError(t, err)

			_, err = testApp.AnteHandler()(ctx, tx, false)
			if tc.wantErr {
				require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
				require.ErrorContains(t, err, "post-quantum")
				require.Nil(t, testApp.AccountKeeper.GetAccount(ctx, addr).GetPubKey())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, testApp.AccountKeeper.GetAccount(ctx, addr).GetPubKey())
		})
	}
}

func keyAddress(t *testing.T, kr keyring.Keyring, name string) sdk.AccAddress {
	t.Helper()
	rec, err := kr.Key(name)
	require.NoError(t, err)
	addr, err := rec.GetAddress()
	require.NoError(t, err)
	return addr
}
