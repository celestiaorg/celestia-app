package app_test

import (
	"testing"

	upgradetypes "cosmossdk.io/x/upgrade/types"
	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	"github.com/cosmos/cosmos-sdk/crypto/keys/ed25519"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	vestingtypes "github.com/cosmos/cosmos-sdk/x/auth/vesting/types"
	stakingkeeper "github.com/cosmos/cosmos-sdk/x/staking/keeper"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
	"github.com/stretchr/testify/require"
)

// TestV13UpgradeSetsKeyRotationFeePool checks that the v13 upgrade leaves a
// module account at the key rotation fee pool address, whatever account a
// chain from before v13 has there, and that a consensus key rotation then works.
func TestV13UpgradeSetsKeyRotationFeePool(t *testing.T) {
	poolAddr := authtypes.NewModuleAddress(stakingtypes.KeyRotationFeePoolName)
	coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1))

	tests := []struct {
		name string
		// existing returns the account at the pool address before the upgrade.
		existing func(t *testing.T, base *authtypes.BaseAccount) sdk.AccountI
	}{
		{name: "no account"},
		{name: "base account", existing: func(_ *testing.T, base *authtypes.BaseAccount) sdk.AccountI { return base }},
		{name: "vesting account", existing: func(t *testing.T, base *authtypes.BaseAccount) sdk.AccountI {
			acc, err := vestingtypes.NewDelayedVestingAccount(base, coins, 1<<40)
			require.NoError(t, err)
			return acc
		}},
		{name: "module account", existing: func(_ *testing.T, base *authtypes.BaseAccount) sdk.AccountI {
			return authtypes.NewModuleAccount(base, stakingtypes.KeyRotationFeePoolName, authtypes.Burner)
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			accounts := testfactory.GenerateAccounts(1)
			testApp, _, kr := util.NewTestAppWithGenesisSet(app.DefaultConsensusParams(), accounts...)
			ctx := testApp.NewContext(false).WithBlockHeight(1)
			funder := testfactory.GetAddress(kr, accounts[0])

			accountNumber := testApp.AccountKeeper.GetAccount(ctx, poolAddr).GetAccountNumber()
			testApp.AccountKeeper.RemoveAccount(ctx, testApp.AccountKeeper.GetAccount(ctx, poolAddr))
			if tc.existing != nil {
				base := authtypes.NewBaseAccount(poolAddr, nil, accountNumber, 0)
				testApp.AccountKeeper.SetAccount(ctx, tc.existing(t, base))
				require.NoError(t, testApp.BankKeeper.SendCoins(ctx, funder, poolAddr, coins))
			}
			balance := testApp.BankKeeper.GetAllBalances(ctx, poolAddr)

			require.NoError(t, testApp.UpgradeKeeper.ApplyUpgrade(ctx, upgradetypes.Plan{Name: "v13", Height: ctx.BlockHeight()}))

			pool, ok := testApp.AccountKeeper.GetAccount(ctx, poolAddr).(*authtypes.ModuleAccount)
			require.True(t, ok)
			require.NoError(t, pool.Validate())
			require.Equal(t, stakingtypes.KeyRotationFeePoolName, pool.GetName())
			require.Equal(t, []string{authtypes.Burner}, pool.GetPermissions())
			if tc.existing != nil {
				require.Equal(t, accountNumber, pool.GetAccountNumber())
			}
			require.Equal(t, balance, testApp.BankKeeper.GetAllBalances(ctx, poolAddr))

			validators, err := testApp.StakingKeeper.GetAllValidators(ctx)
			require.NoError(t, err)
			operator, err := sdk.ValAddressFromBech32(validators[0].GetOperator())
			require.NoError(t, err)
			params, err := testApp.StakingKeeper.GetParams(ctx)
			require.NoError(t, err)
			require.NoError(t, testApp.BankKeeper.SendCoins(ctx, funder, sdk.AccAddress(operator), sdk.NewCoins(params.KeyRotationFee)))
			msg, err := stakingtypes.NewMsgRotateConsPubKey(operator.String(), ed25519.GenPrivKey().PubKey())
			require.NoError(t, err)
			_, err = stakingkeeper.NewMsgServerImpl(testApp.StakingKeeper).RotateConsPubKey(ctx, msg)
			require.NoError(t, err)
			// The fee is burned; coins that were in the pool before stay there.
			require.Equal(t, balance, testApp.BankKeeper.GetAllBalances(ctx, poolAddr))
		})
	}
}
