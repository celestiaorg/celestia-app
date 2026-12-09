package app_test

import (
	"testing"
	"time"

	circuitkeeper "cosmossdk.io/x/circuit/keeper"
	circuittypes "cosmossdk.io/x/circuit/types"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/ante"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	govtypes "github.com/cosmos/cosmos-sdk/x/gov/types"
	"github.com/stretchr/testify/require"
)

// TestECDSAFreeze checks that a governance MsgTripCircuitBreaker for
// ante.ECDSAFreezeKey makes the app's ante handler reject a tx signed by a
// secp256k1 account from app version 14, and that a reset lifts the freeze.
func TestECDSAFreeze(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := []string{"a"}
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)

	addr := testfactory.GetAddress(kr, accounts[0])
	acc := testutil.DirectQueryAccount(testApp, addr)
	signer := createSigner(t, kr, accounts[0], enc.TxConfig, acc.GetAccountNumber())
	msg := banktypes.NewMsgSend(addr, addr, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(200_000, appconsts.DefaultMinGasPrice))
	require.NoError(t, err)
	tx, err := enc.TxConfig.TxDecoder()(rawTx)
	require.NoError(t, err)

	govAddr := authtypes.NewModuleAddress(govtypes.ModuleName).String()
	circuitServer := circuitkeeper.NewMsgServerImpl(testApp.CircuitKeeper)

	runAnte := func(appVersion uint64) error {
		ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: testApp.LastBlockHeight() + 1})
		ctx, _ = ctx.CacheContext()
		ctx = ctx.WithConsensusParams(cmtproto.ConsensusParams{
			Block:   &cmtproto.BlockParams{MaxBytes: 1, MaxGas: -1},
			Version: &cmtproto.VersionParams{App: appVersion},
		})
		_, err := testApp.AnteHandler()(ctx, tx, false)
		return err
	}

	require.NoError(t, runAnte(appconsts.ECDSAFreezeAppVersion), "freeze off")

	ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID})
	_, err = circuitServer.TripCircuitBreaker(ctx, &circuittypes.MsgTripCircuitBreaker{
		Authority:   govAddr,
		MsgTypeUrls: []string{ante.ECDSAFreezeKey},
	})
	require.NoError(t, err)

	require.NoError(t, runAnte(appconsts.ECDSAFreezeAppVersion-1), "freeze on before activation")
	require.ErrorIs(t, runAnte(appconsts.ECDSAFreezeAppVersion), sdkerrors.ErrUnauthorized, "freeze on")

	_, err = circuitServer.ResetCircuitBreaker(ctx, &circuittypes.MsgResetCircuitBreaker{
		Authority:   govAddr,
		MsgTypeUrls: []string{ante.ECDSAFreezeKey},
	})
	require.NoError(t, err)
	require.NoError(t, runAnte(appconsts.ECDSAFreezeAppVersion), "freeze reset")
}

// TestECDSAFreezeBlock checks the block path at app version 14: once
// governance trips ante.ECDSAFreezeKey, PrepareProposal drops a tx signed by a
// secp256k1 account and ProcessProposal rejects a proposal that contains one.
func TestECDSAFreezeBlock(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	signer := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)(0)
	from, to := testfactory.GetAddress(kr, accounts[0]), testfactory.GetAddress(kr, accounts[1])
	msg := banktypes.NewMsgSend(from, to, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1)))
	rawTx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(200_000, appconsts.DefaultMinGasPrice))
	require.NoError(t, err)

	// Write to the uncommitted store, which the proposal contexts read.
	ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: testApp.LastBlockHeight()})
	require.NoError(t, testApp.SetAppVersion(ctx, appconsts.ECDSAFreezeAppVersion))

	prepare := func() [][]byte {
		t.Helper()
		resp, err := testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    [][]byte{rawTx},
			Height: testApp.LastBlockHeight() + 1,
			Time:   time.Now(),
		})
		require.NoError(t, err)
		return resp.Txs
	}
	process := func() abci.ResponseProcessProposal_ProposalStatus {
		t.Helper()
		resp, err := testApp.ProcessProposal(processProposalRequest(t, testApp, [][]byte{rawTx}))
		require.NoError(t, err)
		return resp.Status
	}

	require.Equal(t, [][]byte{rawTx}, prepare(), "freeze off: PrepareProposal keeps the tx")
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, process(), "freeze off: ProcessProposal accepts")

	_, err = circuitkeeper.NewMsgServerImpl(testApp.CircuitKeeper).TripCircuitBreaker(ctx, &circuittypes.MsgTripCircuitBreaker{
		Authority:   authtypes.NewModuleAddress(govtypes.ModuleName).String(),
		MsgTypeUrls: []string{ante.ECDSAFreezeKey},
	})
	require.NoError(t, err)

	require.Empty(t, prepare(), "freeze on: PrepareProposal drops the tx")
	require.Equal(t, abci.ResponseProcessProposal_REJECT, process(), "freeze on: ProcessProposal rejects")
}
