package app_test

import (
	"testing"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	pqaccounttypes "github.com/celestiaorg/celestia-app/v13/x/pqaccount/types"
	cmtmldsa65 "github.com/cometbft/cometbft/crypto/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/mldsa65"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/cosmos/cosmos-sdk/x/authz"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	minttypes "github.com/cosmos/cosmos-sdk/x/mint/types"
	"github.com/stretchr/testify/require"
)

// TestMlDsaGateInAnteChain sends a funded ML-DSA-65 account's tx through the
// app's ante handler. While x/pqaccount has ML-DSA-65 keys disabled, the gate
// rejects it. Once governance enables them, the gate lets it through.
func TestMlDsaGateInAnteChain(t *testing.T) {
	testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)

	priv, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	pub := priv.PubKey()
	addr := sdk.AccAddress(pub.Address())
	coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10_000_000))
	require.NoError(t, testApp.BankKeeper.MintCoins(ctx, minttypes.ModuleName, coins))
	require.NoError(t, testApp.BankKeeper.SendCoinsFromModuleToAccount(ctx, minttypes.ModuleName, addr, coins))

	txConfig := testApp.GetTxConfig()
	builder := txConfig.NewTxBuilder()
	require.NoError(t, builder.SetMsgs(banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))))
	builder.SetGasLimit(1_000_000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000)))
	// The gate runs before signature verification, so the signature is a
	// placeholder of the right size.
	require.NoError(t, builder.SetSignatures(signing.SignatureV2{
		PubKey: pub,
		Data:   &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT, Signature: make([]byte, cmtmldsa65.SignatureSize)},
	}))
	tx := builder.GetTx()

	runAnte := func() error {
		cacheCtx, _ := ctx.CacheContext()
		_, err := testApp.AnteHandler()(cacheCtx, tx, false)
		return err
	}

	err = runAnte()
	require.ErrorIs(t, err, sdkerrors.ErrInvalidPubKey)
	require.ErrorContains(t, err, "ML-DSA-65 keys are disabled")

	gov := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	_, err = testApp.PqAccountKeeper.UpdateParams(ctx, &pqaccounttypes.MsgUpdateParams{Authority: gov, Params: pqaccounttypes.Params{MlDsa65Enabled: true}})
	require.NoError(t, err)

	// The gate now lets the tx through. The cosmos-sdk version this app pins
	// has no ML-DSA-65 signature gas cost yet, so a later decorator still
	// rejects it; the change that pins one makes such a tx succeed.
	err = runAnte()
	require.NotContains(t, err.Error(), "ML-DSA-65 keys are disabled")
}

// TestMlDsaGateChecksMsgExecGranter checks, through the app's ante handler and
// codec, that a MsgExec running messages of an ML-DSA-65 granter is rejected
// while ML-DSA-65 keys are disabled.
func TestMlDsaGateChecksMsgExecGranter(t *testing.T) {
	testApp, _, _ := testutil.NewTestAppWithGenesisSet(app.DefaultConsensusParams())
	ctx := testApp.NewContext(false).WithBlockHeight(1)

	priv, err := mldsa65.GenPrivKey()
	require.NoError(t, err)
	granter := testApp.AccountKeeper.NewAccountWithAddress(ctx, sdk.AccAddress(priv.PubKey().Address()))
	require.NoError(t, granter.SetPubKey(priv.PubKey()))
	testApp.AccountKeeper.SetAccount(ctx, granter)

	grantee := secp256k1.GenPrivKey().PubKey()
	granteeAddr := sdk.AccAddress(grantee.Address())
	coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 10_000_000))
	require.NoError(t, testApp.BankKeeper.MintCoins(ctx, minttypes.ModuleName, coins))
	require.NoError(t, testApp.BankKeeper.SendCoinsFromModuleToAccount(ctx, minttypes.ModuleName, granteeAddr, coins))

	send := banktypes.NewMsgSend(granter.GetAddress(), granteeAddr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	exec := authz.NewMsgExec(granteeAddr, []sdk.Msg{send})
	builder := testApp.GetTxConfig().NewTxBuilder()
	require.NoError(t, builder.SetMsgs(&exec))
	builder.SetGasLimit(1_000_000)
	builder.SetFeeAmount(sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000)))
	require.NoError(t, builder.SetSignatures(signing.SignatureV2{
		PubKey: grantee,
		Data:   &signing.SingleSignatureData{SignMode: signing.SignMode_SIGN_MODE_DIRECT, Signature: make([]byte, 64)},
	}))

	cacheCtx, _ := ctx.CacheContext()
	var anteErr error
	require.NotPanics(t, func() { _, anteErr = testApp.AnteHandler()(cacheCtx, builder.GetTx(), false) })
	require.ErrorIs(t, anteErr, sdkerrors.ErrInvalidPubKey)
	require.ErrorContains(t, anteErr, "ML-DSA-65 keys are disabled")
}
