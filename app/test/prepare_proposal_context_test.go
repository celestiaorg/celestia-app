package app_test

import (
	"encoding/json"
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/app/params"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	"github.com/celestiaorg/celestia-app/v12/test/util/genesis"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	"github.com/celestiaorg/celestia-app/v12/test/util/testnode"
	abci "github.com/cometbft/cometbft/abci/types"
	"github.com/cosmos/cosmos-sdk/codec"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// TestTimeInPrepareProposalContext checks that the block time is set in the
// sdk.Context used by the ante handlers in PrepareProposal. Without it a
// vesting account has no vested coins there, so its transactions are always
// filtered out and it can never spend funds.
func TestTimeInPrepareProposalContext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping TestTimeInPrepareProposalContext test in short mode.")
	}
	const vestAccName = "vesting"
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	cfg := testnode.DefaultConfig().WithFundedAccounts(vestAccName)
	vestAccAddr := testfactory.GetAddress(cfg.Genesis.Keyring(), vestAccName)
	// The schedule starts in the past, so some coins have already vested by
	// the time the transaction is included in a block.
	cfg = cfg.WithModifiers(continuousVesting(t, enc.Codec, vestAccAddr, time.Now().Add(-time.Hour), time.Now().Add(time.Hour)))
	cctx, _, _ := testnode.NewNetwork(t, cfg)
	require.NoError(t, cctx.WaitForNextBlock())

	txClient, err := user.SetupTxClient(cctx.GoContext(), cctx.Keyring, cctx.GRPCClient, enc)
	require.NoError(t, err)
	msg := banktypes.NewMsgSend(vestAccAddr, testnode.RandomAddress().(sdk.AccAddress), sdk.NewCoins(sdk.NewCoin(params.BondDenom, math.NewInt(1))))
	res, err := txClient.SubmitTx(cctx.GoContext(), []sdk.Msg{msg}, user.SetGasLimit(1000000), user.SetFee(4000))
	require.NoError(t, err)
	require.Equal(t, abci.CodeTypeOK, res.Code)
}

// continuousVesting locks the whole genesis balance of addr in a continuous
// vesting account.
func continuousVesting(t *testing.T, cdc codec.Codec, addr sdk.AccAddress, start, end time.Time) genesis.Modifier {
	return func(state map[string]json.RawMessage) map[string]json.RawMessage {
		balance := sdk.NewCoins(sdk.NewInt64Coin(params.BondDenom, testnode.DefaultInitialBalance+1))
		var authGenState authtypes.GenesisState
		cdc.MustUnmarshalJSON(state[authtypes.ModuleName], &authGenState)
		accounts, err := authtypes.UnpackAccounts(authGenState.Accounts)
		require.NoError(t, err)
		for i, acc := range accounts {
			if !acc.GetAddress().Equals(addr) {
				continue
			}
			accounts[i], err = vestingtypes.NewContinuousVestingAccount(acc.(*authtypes.BaseAccount), balance, start.Unix(), end.Unix())
			require.NoError(t, err)
		}
		authGenState.Accounts, err = authtypes.PackAccounts(accounts)
		require.NoError(t, err)
		state[authtypes.ModuleName] = cdc.MustMarshalJSON(&authGenState)
		return state
	}
}
