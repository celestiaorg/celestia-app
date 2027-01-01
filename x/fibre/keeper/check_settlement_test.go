package keeper_test

import (
	"time"

	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// TestCheckSettlementGasBudget checks that CheckSettlement accepts a settlement
// that reduces up to 100 pending withdrawals, rejects one that reduces 200
// however much gas the tx has, and changes no state.
func (suite *MsgServerTestSuite) TestCheckSettlementGasBudget() {
	for _, tc := range []struct {
		withdrawals int64
		wantErr     error
	}{
		{withdrawals: 3},
		{withdrawals: 100},
		{withdrawals: 200, wantErr: sdkerrors.ErrOutOfGas},
	} {
		suite.SetupTest()
		privKey := secp256k1.GenPrivKey()
		pubKey := *privKey.PubKey().(*secp256k1.PubKey)
		signer := sdk.AccAddress(pubKey.Address()).String()
		promise := suite.createPaymentPromise(pubKey, privKey)

		// Pending withdrawals lock the whole balance, which is one payment.
		payment := types.PaymentAmount(promise.BlobSize)
		suite.Require().Greater(payment.Amount.Int64(), tc.withdrawals)
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{Signer: signer, Balance: payment, AvailableBalance: sdk.NewInt64Coin(appconsts.BondDenom, 0)})
		for i := range tc.withdrawals {
			amount := sdk.NewInt64Coin(appconsts.BondDenom, 1)
			if i == tc.withdrawals-1 {
				amount = payment.SubAmount(amount.Amount.MulRaw(i))
			}
			requested := suite.ctx.BlockTime().Add(-time.Duration(i+1) * time.Second)
			suite.keeper.SetWithdrawal(suite.ctx, types.Withdrawal{Signer: signer, Amount: amount, RequestedTimestamp: requested, AvailableTimestamp: requested.Add(24 * time.Hour)})
		}

		ctx := suite.ctx.WithGasMeter(storetypes.NewGasMeter(100_000_000))
		suite.Require().ErrorIs(suite.keeper.CheckSettlement(ctx, &promise, types.CheckTxSettlementGasReserve), tc.wantErr)
		suite.Require().Zero(ctx.GasMeter().GasConsumed())
		suite.Require().Len(suite.keeper.GetWithdrawalsBySigner(suite.ctx, signer), int(tc.withdrawals))
		escrow, _ := suite.keeper.GetEscrowAccount(suite.ctx, signer)
		suite.Require().Equal(payment, escrow.Balance)
	}
}
