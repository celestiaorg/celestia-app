package app_test

import (
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	sdk "github.com/cosmos/cosmos-sdk/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestGRPCStatusErrorTxResult pins the result of a tx whose message handler
// returns a gRPC status error. The result code is part of LastResultsHash, so
// it must stay 1 (unclassified error) whatever interfaces the error type of
// google.golang.org/grpc implements.
func TestGRPCStatusErrorTxResult(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(1)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	signer := newSignerFactory(t, kr, enc.TxConfig, accounts, queryAccountInfo(testApp, accounts, kr))(0)

	validators, err := testApp.StakingKeeper.GetAllValidators(uncachedContext(testApp))
	require.NoError(t, err)
	require.NotEmpty(t, validators)

	// The account has no unbonding delegation, which x/staking reports with
	// status.Errorf(codes.NotFound, ...).
	msg := &stakingtypes.MsgCancelUnbondingDelegation{
		DelegatorAddress: testfactory.GetAddress(kr, accounts[0]).String(),
		ValidatorAddress: validators[0].OperatorAddress,
		Amount:           sdk.NewCoin(appconsts.BondDenom, math.NewInt(1)),
		CreationHeight:   1,
	}
	tx, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimitAndGasPrice(1_000_000, appconsts.DefaultMinGasPrice))
	require.NoError(t, err)

	res := commitBlock(t, testApp, tx)
	require.Len(t, res.TxResults, 1)
	result := res.TxResults[0]
	require.Contains(t, result.Log, "code = NotFound", "the handler must return a gRPC status error")
	require.Equal(t, uint32(1), result.Code, result.Log)
	require.Equal(t, "undefined", result.Codespace)
	require.Empty(t, result.Data)
}
