package keeper_test

import (
	"time"

	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// TestWithdrawalPayoutsPerBlockAreLimited checks that one block pays at most a
// fixed number of matured withdrawals, oldest first, and that later blocks pay
// the rest.
func (suite *ABCITestSuite) TestWithdrawalPayoutsPerBlockAreLimited() {
	const (
		limit   = 1000
		backlog = 2*limit + 5
	)
	start := suite.ctx.BlockTime()
	signer := sdk.AccAddress("withdrawal_signer___").String()
	balance := sdk.NewInt64Coin(appconsts.BondDenom, backlog)
	suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{
		Signer: signer, Balance: balance, AvailableBalance: sdk.NewInt64Coin(appconsts.BondDenom, 0),
	})
	for i := range backlog {
		requested := start.Add(time.Duration(i) * time.Second)
		suite.keeper.SetWithdrawal(suite.ctx, types.Withdrawal{
			Signer: signer, Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1),
			RequestedTimestamp: requested, AvailableTimestamp: requested.Add(time.Hour),
		})
	}

	ctx := suite.ctx.WithBlockTime(start.Add(24 * time.Hour))
	for _, paid := range []int{limit, 2 * limit, backlog, backlog} {
		suite.Require().NoError(suite.keeper.BeginBlocker(ctx))
		pending := suite.keeper.GetWithdrawalsBySigner(ctx, signer)
		suite.Require().Len(pending, backlog-paid)
		if len(pending) > 0 {
			suite.Require().Equal(start.Add(time.Duration(paid)*time.Second), pending[0].RequestedTimestamp)
		}
		account, _ := suite.keeper.GetEscrowAccount(ctx, signer)
		suite.Require().Equal(int64(backlog-paid), account.Balance.Amount.Int64())
	}
}
