package keeper_test

import (
	"time"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// TestRequestWithdrawalLimitsPendingWithdrawals checks that an escrow account
// has at most MaxPendingWithdrawals pending withdrawals, and that the limit is
// per account and applies only to withdrawals that are still pending.
func (suite *MsgServerTestSuite) TestRequestWithdrawalLimitsPendingWithdrawals() {
	const limit = types.MaxPendingWithdrawals
	newEscrow := func() string {
		signer := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String()
		balance := sdk.NewInt64Coin(appconsts.BondDenom, 10*limit)
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{Signer: signer, Balance: balance, AvailableBalance: balance})
		return signer
	}
	start := suite.ctx.BlockTime()
	request := func(signer string, second int) error {
		ctx := suite.ctx.WithBlockTime(start.Add(time.Duration(second) * time.Second))
		_, err := suite.msgServer.RequestWithdrawal(ctx, &types.MsgRequestWithdrawal{Signer: signer, Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1)})
		return err
	}

	signer, other := newEscrow(), newEscrow()
	for i := range limit {
		suite.Require().NoError(request(signer, i))
	}
	before, _ := suite.keeper.GetEscrowAccount(suite.ctx, signer)
	suite.Require().ErrorContains(request(signer, limit), "pending withdrawals")
	after, _ := suite.keeper.GetEscrowAccount(suite.ctx, signer)
	suite.Require().Equal(before, after)
	suite.Require().Len(suite.keeper.GetWithdrawalsBySigner(suite.ctx, signer), limit)
	suite.Require().NoError(request(other, limit))

	suite.keeper.DeleteWithdrawal(suite.ctx, suite.keeper.GetWithdrawalsBySigner(suite.ctx, signer)[0])
	suite.Require().NoError(request(signer, limit))
}
