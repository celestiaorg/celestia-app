package keeper_test

import (
	"testing"
	"time"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
)

// smallestBlobSize is the smallest Fibre blob.
const smallestBlobSize uint32 = 1

// TestPaymentPromiseTimeoutUnderfundedEscrow verifies that a timeout settles
// against whatever the escrow still holds when the escrow cannot cover the
// full payment.
func (suite *MsgServerTestSuite) TestPaymentPromiseTimeoutUnderfundedEscrow() {
	params := suite.keeper.GetParams(suite.ctx)
	expiredCreationTime := suite.ctx.BlockTime().Add(-2 * params.PaymentPromiseTimeout)
	processor := sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address()).String()

	suite.T().Run("charges the remaining available balance", func(t *testing.T) {
		signerPubKey, privKey, signer := suite.newSigner()
		promise := suite.createPaymentPromiseWithTime(signerPubKey, privKey, expiredCreationTime)
		payment := types.PaymentAmount(promise.BlobSize)
		remainingBalance := payment.SubAmount(payment.Amount.QuoRaw(2))
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{
			Signer:           signer,
			Balance:          remainingBalance,
			AvailableBalance: remainingBalance,
		})

		transfers := suite.recordModuleTransfers()
		defer func() { suite.bankKeeper.SendCoinsFromModuleToModuleFn = nil }()

		_, err := suite.msgServer.PaymentPromiseTimeout(suite.ctx, &types.MsgPaymentPromiseTimeout{
			Signer:         processor,
			PaymentPromise: promise,
		})
		suite.Require().NoError(err)

		escrow, found := suite.keeper.GetEscrowAccount(suite.ctx, signer)
		suite.Require().True(found)
		suite.True(escrow.Balance.IsZero())
		suite.True(escrow.AvailableBalance.IsZero())

		suite.Require().Len(*transfers, 1)
		suite.Equal(types.ModuleName, (*transfers)[0].from)
		suite.Equal(authtypes.FeeCollectorName, (*transfers)[0].to)
		suite.Equal(sdk.NewCoins(remainingBalance), (*transfers)[0].amt)

		suite.True(suite.keeper.IsPaymentPromiseProcessed(suite.ctx, &promise))
	})

	suite.T().Run("charges the remaining balance out of a pending withdrawal", func(t *testing.T) {
		uploadTime := suite.ctx.BlockTime()
		signerPubKey, privKey, uploader := suite.newSigner()
		largestBlobSize := uint32(fibre.DefaultProtocolParams.MaxBlobSize)

		largePayment := types.PaymentAmount(largestBlobSize)
		smallPayment := types.PaymentAmount(smallestBlobSize)
		remainingBalance := largePayment.Sub(smallPayment)

		// The uploader deposits exactly the price of the large blob.
		_, err := suite.msgServer.DepositToEscrow(suite.ctx, &types.MsgDepositToEscrow{
			Signer: uploader,
			Amount: largePayment,
		})
		suite.Require().NoError(err)

		// Validators accept the large promise because the escrow covers it.
		largePromise := suite.createPaymentPromiseWithSize(signerPubKey, privKey, uploadTime, largestBlobSize)
		_, err = suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &largePromise)
		suite.Require().NoError(err)

		// The uploader times out a small promise of their own, which leaves
		// the escrow short of the large payment, then requests withdrawal of
		// everything that is left.
		smallPromise := suite.createPaymentPromiseWithSize(signerPubKey, privKey, expiredCreationTime, smallestBlobSize)
		_, err = suite.msgServer.PaymentPromiseTimeout(suite.ctx, &types.MsgPaymentPromiseTimeout{
			Signer:         uploader,
			PaymentPromise: smallPromise,
		})
		suite.Require().NoError(err)
		_, err = suite.msgServer.RequestWithdrawal(suite.ctx, &types.MsgRequestWithdrawal{
			Signer: uploader,
			Amount: remainingBalance,
		})
		suite.Require().NoError(err)

		// The large promise expires and a processor submits its timeout.
		afterExpiry := suite.ctx.WithBlockTime(uploadTime.Add(2 * params.PaymentPromiseTimeout))
		transfers := suite.recordModuleTransfers()
		defer func() { suite.bankKeeper.SendCoinsFromModuleToModuleFn = nil }()

		_, err = suite.msgServer.PaymentPromiseTimeout(afterExpiry, &types.MsgPaymentPromiseTimeout{
			Signer:         processor,
			PaymentPromise: largePromise,
		})
		suite.Require().NoError(err)

		escrow, found := suite.keeper.GetEscrowAccount(afterExpiry, uploader)
		suite.Require().True(found)
		suite.True(escrow.Balance.IsZero())
		suite.True(escrow.AvailableBalance.IsZero())
		suite.Empty(suite.keeper.GetWithdrawalsBySigner(afterExpiry, uploader))

		suite.Require().Len(*transfers, 1)
		suite.Equal(sdk.NewCoins(remainingBalance), (*transfers)[0].amt)

		suite.True(suite.keeper.IsPaymentPromiseProcessed(afterExpiry, &largePromise))
	})

	suite.T().Run("an empty escrow fails and leaves the promise unprocessed", func(t *testing.T) {
		signerPubKey, privKey, signer := suite.newSigner()
		promise := suite.createPaymentPromiseWithTime(signerPubKey, privKey, expiredCreationTime)
		emptyBalance := sdk.NewInt64Coin(appconsts.BondDenom, 0)
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{
			Signer:           signer,
			Balance:          emptyBalance,
			AvailableBalance: emptyBalance,
		})

		transfers := suite.recordModuleTransfers()
		defer func() { suite.bankKeeper.SendCoinsFromModuleToModuleFn = nil }()

		resp, err := suite.msgServer.PaymentPromiseTimeout(suite.ctx, &types.MsgPaymentPromiseTimeout{
			Signer:         processor,
			PaymentPromise: promise,
		})
		suite.Require().Error(err)
		suite.Nil(resp)
		suite.Contains(err.Error(), "insufficient balance in escrow account")

		suite.Empty(*transfers)
		suite.False(suite.keeper.IsPaymentPromiseProcessed(suite.ctx, &promise))
	})

	suite.T().Run("one utia short fails normal validation but passes timeout validation", func(t *testing.T) {
		signerPubKey, privKey, signer := suite.newSigner()
		promise := suite.createPaymentPromise(signerPubKey, privKey)
		payment := types.PaymentAmount(promise.BlobSize)
		oneUtiaShort := payment.SubAmount(math.OneInt())
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{
			Signer:           signer,
			Balance:          oneUtiaShort,
			AvailableBalance: oneUtiaShort,
		})

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &promise)
		suite.Require().Error(err)
		suite.Contains(err.Error(), "insufficient balance in escrow account")

		_, err = suite.keeper.ValidatePaymentPromiseStatefulForTimeout(suite.ctx, &promise)
		suite.Require().NoError(err)
	})
}

// createPaymentPromiseWithSize builds a validly signed promise with the given
// creation time and blob size.
func (suite *MsgServerTestSuite) createPaymentPromiseWithSize(signerPubKey secp256k1.PubKey, privKey *secp256k1.PrivKey, creationTime time.Time, blobSize uint32) types.PaymentPromise {
	paymentPromise := suite.createPaymentPromiseWithTime(signerPubKey, privKey, creationTime)
	paymentPromise.BlobSize = blobSize

	pp := fibre.PaymentPromise{}
	suite.Require().NoError(pp.FromProto(&paymentPromise))
	signBytes, err := pp.SignBytes()
	suite.Require().NoError(err)
	signature, err := privKey.Sign(signBytes)
	suite.Require().NoError(err)
	paymentPromise.Signature = signature

	return paymentPromise
}
