package keeper_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"cosmossdk.io/log"
	"cosmossdk.io/store"
	"cosmossdk.io/store/metrics"
	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/fibre"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/keeper"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/celestiaorg/go-square/v4/share"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	dbm "github.com/cosmos/cosmos-db"
	"github.com/cosmos/cosmos-sdk/codec"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	grpctypes "github.com/cosmos/cosmos-sdk/types/grpc"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type KeeperTestSuite struct {
	suite.Suite

	ctx    sdk.Context
	keeper *keeper.Keeper
	cdc    codec.Codec

	// constructor inputs, retained so a test can rebuild the keeper with the
	// promise cache enabled.
	storeKey      storetypes.StoreKey
	bankKeeper    types.BankKeeper
	stakingKeeper types.StakingKeeper
	authority     string
}

func TestKeeperTestSuite(t *testing.T) {
	suite.Run(t, new(KeeperTestSuite))
}

func (suite *KeeperTestSuite) SetupTest() {
	storeKey := storetypes.NewKVStoreKey(types.StoreKey)
	tkey := storetypes.NewTransientStoreKey("transient_test")

	db := dbm.NewMemDB()
	stateStore := store.NewCommitMultiStore(db, log.NewNopLogger(), metrics.NewNoOpMetrics())
	stateStore.MountStoreWithDB(storeKey, storetypes.StoreTypeIAVL, db)
	stateStore.MountStoreWithDB(tkey, storetypes.StoreTypeTransient, nil)
	require.NoError(suite.T(), stateStore.LoadLatestVersion())

	registry := codectypes.NewInterfaceRegistry()
	suite.cdc = codec.NewProtoCodec(registry)

	mockBankKeeper := &MockBankKeeper{}
	authority := authtypes.NewModuleAddress("gov").String()
	suite.ctx = sdk.NewContext(stateStore, cmtproto.Header{ChainID: "test-chain", Time: time.Now().UTC(), Height: 100}, false, nil)
	mockStakingKeeper := &MockStakingKeeper{}
	suite.storeKey, suite.bankKeeper, suite.stakingKeeper, suite.authority = storeKey, mockBankKeeper, mockStakingKeeper, authority
	suite.keeper = keeper.NewKeeper(suite.cdc, storeKey, mockBankKeeper, mockStakingKeeper, &MockAccountKeeper{}, authority, false, nil)
	suite.keeper.SetParams(suite.ctx, types.DefaultParams())
}

func (suite *KeeperTestSuite) TestSetGetParams() {
	suite.T().Run("keeper should have default params", func(t *testing.T) {
		params := suite.keeper.GetParams(suite.ctx)
		suite.Equal(types.DefaultParams(), params)
	})

	suite.T().Run("keeper should set and get params", func(t *testing.T) {
		want := types.NewParams(
			48*time.Hour, // WithdrawalDelay
			2*time.Hour,  // PaymentPromiseTimeout
			2000,         // PaymentPromiseHeightWindow
			8*time.Hour,  // ShardRetention
			512<<30,      // FullStakeStorageBudget
		)
		suite.keeper.SetParams(suite.ctx, want)
		got := suite.keeper.GetParams(suite.ctx)
		suite.Equal(want, got)
	})
}

func (suite *KeeperTestSuite) TestEscrowAccount() {
	signer := "celestia15drmhzw5kwgenvemy30rqqqgq52axf5wwrruf7"

	suite.T().Run("keeper should return false for non-existent account", func(t *testing.T) {
		_, found := suite.keeper.GetEscrowAccount(suite.ctx, signer)
		suite.False(found)
	})

	suite.T().Run("keeper should set and get account", func(t *testing.T) {
		want := types.EscrowAccount{
			Signer:           signer,
			Balance:          sdk.NewInt64Coin("utia", 1000),
			AvailableBalance: sdk.NewInt64Coin("utia", 800),
		}

		suite.keeper.SetEscrowAccount(suite.ctx, want)
		got, found := suite.keeper.GetEscrowAccount(suite.ctx, signer)

		suite.True(found)
		suite.Equal(want.Signer, got.Signer)
		suite.Equal(want.Balance, got.Balance)
		suite.Equal(want.AvailableBalance, got.AvailableBalance)
	})

	suite.T().Run("keeper should delete account", func(t *testing.T) {
		suite.keeper.DeleteEscrowAccount(suite.ctx, signer)
		_, found := suite.keeper.GetEscrowAccount(suite.ctx, signer)
		suite.False(found)
	})
}

func (suite *KeeperTestSuite) TestWithdrawal() {
	signer := "celestia15drmhzw5kwgenvemy30rqqqgq52axf5wwrruf7"
	testTime := suite.ctx.BlockTime()

	suite.T().Run("keeper should return false for non-existent withdrawal", func(t *testing.T) {
		_, found := suite.keeper.GetWithdrawal(suite.ctx, signer, testTime)
		suite.False(found)
	})

	suite.T().Run("keeper should set and get withdrawal", func(t *testing.T) {
		params := suite.keeper.GetParams(suite.ctx)
		want := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 500),
			RequestedTimestamp: testTime,
			AvailableTimestamp: testTime.Add(params.WithdrawalDelay),
		}

		suite.keeper.SetWithdrawal(suite.ctx, want)
		got, found := suite.keeper.GetWithdrawal(suite.ctx, signer, testTime)

		suite.True(found)
		suite.Equal(want, got)
	})

	suite.T().Run("keeper should delete withdrawal", func(t *testing.T) {
		params := suite.keeper.GetParams(suite.ctx)
		withdrawal := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 500),
			RequestedTimestamp: testTime,
			AvailableTimestamp: testTime.Add(params.WithdrawalDelay),
		}
		suite.keeper.DeleteWithdrawal(suite.ctx, withdrawal)
		_, found := suite.keeper.GetWithdrawal(suite.ctx, signer, testTime)
		suite.False(found)
	})

	suite.T().Run("keeper should get withdrawals by signer", func(t *testing.T) {
		params := suite.keeper.GetParams(suite.ctx)
		requestedAt := testTime.Add(2 * time.Hour)
		want := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 100),
			RequestedTimestamp: requestedAt,
			AvailableTimestamp: requestedAt.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, want)
		withdrawals := suite.keeper.GetWithdrawalsBySigner(suite.ctx, signer)
		suite.Len(withdrawals, 1)
		suite.Equal(want, withdrawals[0])
	})

	suite.T().Run("keeper should parse withdrawals by available key", func(t *testing.T) {
		testSigner := "celestia15drmhzw5kwgenvemy30rqqqgq52axf5wwrruf7"
		testRequestedAt := testTime.Add(1 * time.Hour)
		testAvailableAt := testTime.Add(10 * time.Hour)

		// Create a key using the types function
		key := types.WithdrawalsByAvailableKey(testAvailableAt, testRequestedAt, testSigner)

		// Parse it back
		parsedAvailable, parsedRequested, parsedSigner, err := suite.keeper.ParseWithdrawalsByAvailableKey(key)
		suite.NoError(err)

		// Verify parsed values match original
		suite.Equal(testAvailableAt, parsedAvailable, "parsed available time should match original")
		suite.Equal(testRequestedAt, parsedRequested, "parsed requested time should match original")
		suite.Equal(testSigner, parsedSigner, "parsed signer should match original")

		// Test with different signer (different length)
		testSigner2 := "celestia1abcdefghijklmnopqrstuvwxyz12345678901234"
		testRequestedAt2 := testTime.Add(2 * time.Hour)
		testAvailableAt2 := testTime.Add(20 * time.Hour)

		key2 := types.WithdrawalsByAvailableKey(testAvailableAt2, testRequestedAt2, testSigner2)
		parsedAvailable2, parsedRequested2, parsedSigner2, err2 := suite.keeper.ParseWithdrawalsByAvailableKey(key2)
		suite.NoError(err2)
		suite.Equal(testAvailableAt2, parsedAvailable2, "parsed available time should match original")
		suite.Equal(testRequestedAt2, parsedRequested2, "parsed requested time should match original")
		suite.Equal(testSigner2, parsedSigner2, "parsed signer should match original")

		// Test that we can distinguish between different times and signers
		suite.NotEqual(parsedAvailable, parsedAvailable2, "different available times should parse differently")
		suite.NotEqual(parsedRequested, parsedRequested2, "different requested times should parse differently")
		suite.NotEqual(parsedSigner, parsedSigner2, "different signers should parse differently")

		// Same available+signer but different requested must produce distinct keys
		keySameAvailable := types.WithdrawalsByAvailableKey(testAvailableAt, testRequestedAt2, testSigner)
		suite.NotEqual(key, keySameAvailable, "requested timestamp must uniquify the available-index key")
	})

	suite.T().Run("keeper should get withdrawals by available timestamp", func(t *testing.T) {
		// Use unique timestamps to avoid conflicts with previous tests
		params := suite.keeper.GetParams(suite.ctx)
		baseTime := testTime.Add(100 * time.Hour) // Far in the future to avoid conflicts
		signer2 := "celestia1xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx5wwrruf7"

		// Withdrawal 1: available earliest
		withdrawal1 := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 100),
			RequestedTimestamp: baseTime,
			AvailableTimestamp: baseTime.Add(params.WithdrawalDelay),
		}

		// Withdrawal 2: available in the middle
		withdrawal2 := types.Withdrawal{
			Signer:             signer2,
			Amount:             sdk.NewInt64Coin("utia", 200),
			RequestedTimestamp: baseTime.Add(1 * time.Hour),
			AvailableTimestamp: baseTime.Add(1 * time.Hour).Add(params.WithdrawalDelay),
		}

		// Withdrawal 3: available latest (should NOT be included)
		withdrawal3 := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 300),
			RequestedTimestamp: baseTime.Add(2 * time.Hour),
			AvailableTimestamp: baseTime.Add(2 * time.Hour).Add(params.WithdrawalDelay),
		}

		suite.keeper.SetWithdrawal(suite.ctx, withdrawal1)
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal2)
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal3)

		// Query for withdrawals available up to withdrawal2's time (inclusive)
		queryTime := withdrawal2.AvailableTimestamp
		iterator := suite.keeper.GetWithdrawalsByAvailableIterator(suite.ctx, queryTime)
		defer iterator.Close()

		// Should find withdrawal1 and withdrawal2, but not withdrawal3
		var foundWithdrawals []types.Withdrawal
		for ; iterator.Valid(); iterator.Next() {
			availableAt, requestedAt, signerFromKey, err := suite.keeper.ParseWithdrawalsByAvailableKey(iterator.Key())
			suite.NoError(err)

			// Skip if not one of our test withdrawals (from previous tests)
			if availableAt.Before(baseTime.Add(params.WithdrawalDelay)) {
				continue
			}

			suite.False(availableAt.After(queryTime), "withdrawal should be available before or at query time")

			var withdrawal types.Withdrawal
			suite.cdc.MustUnmarshal(iterator.Value(), &withdrawal)
			suite.Equal(signerFromKey, withdrawal.Signer, "signer from key should match withdrawal signer")
			suite.Equal(requestedAt, withdrawal.RequestedTimestamp, "requested time from key should match withdrawal")
			foundWithdrawals = append(foundWithdrawals, withdrawal)
		}

		// Should have found exactly 2 withdrawals
		suite.Len(foundWithdrawals, 2, "should find withdrawals 1 and 2")
		suite.Equal(withdrawal1, foundWithdrawals[0], "first withdrawal should match")
		suite.Equal(withdrawal2, foundWithdrawals[1], "second withdrawal should match")
	})
}

func (suite *KeeperTestSuite) TestReduceWithdrawalsForPayment() {
	signer := "celestia15drmhzw5kwgenvemy30rqqqgq52axf5wwrruf7"
	params := suite.keeper.GetParams(suite.ctx)
	baseTime := suite.ctx.BlockTime().Add(200 * time.Hour) // Far in the future to avoid conflicts

	suite.T().Run("single withdrawal fully consumed", func(t *testing.T) {
		withdrawal := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 500),
			RequestedTimestamp: baseTime,
			AvailableTimestamp: baseTime.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal)

		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, signer, sdk.NewInt64Coin("utia", 500))
		suite.NoError(err)

		withdrawals := suite.keeper.GetWithdrawalsBySigner(suite.ctx, signer)
		suite.Empty(withdrawals)
	})

	suite.T().Run("single withdrawal partially reduced", func(t *testing.T) {
		requestedAt := baseTime.Add(1 * time.Hour)
		withdrawal := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 500),
			RequestedTimestamp: requestedAt,
			AvailableTimestamp: requestedAt.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal)

		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, signer, sdk.NewInt64Coin("utia", 200))
		suite.NoError(err)

		got, found := suite.keeper.GetWithdrawal(suite.ctx, signer, requestedAt)
		suite.True(found)
		suite.Equal(sdk.NewInt64Coin("utia", 300), got.Amount)

		// cleanup
		suite.keeper.DeleteWithdrawal(suite.ctx, got)
	})

	suite.T().Run("multiple withdrawals consumed oldest first", func(t *testing.T) {
		requestedAt1 := baseTime.Add(2 * time.Hour)
		requestedAt2 := baseTime.Add(3 * time.Hour)
		w1 := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 300),
			RequestedTimestamp: requestedAt1,
			AvailableTimestamp: requestedAt1.Add(params.WithdrawalDelay),
		}
		w2 := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 400),
			RequestedTimestamp: requestedAt2,
			AvailableTimestamp: requestedAt2.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, w1)
		suite.keeper.SetWithdrawal(suite.ctx, w2)

		// Consume 500: should fully consume w1 (300) and partially reduce w2 (200 remaining)
		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, signer, sdk.NewInt64Coin("utia", 500))
		suite.NoError(err)

		_, found := suite.keeper.GetWithdrawal(suite.ctx, signer, requestedAt1)
		suite.False(found, "first withdrawal should be fully consumed")

		got, found := suite.keeper.GetWithdrawal(suite.ctx, signer, requestedAt2)
		suite.True(found, "second withdrawal should still exist")
		suite.Equal(sdk.NewInt64Coin("utia", 200), got.Amount)

		// cleanup
		suite.keeper.DeleteWithdrawal(suite.ctx, got)
	})

	suite.T().Run("remaining zero is a no-op", func(t *testing.T) {
		requestedAt := baseTime.Add(4 * time.Hour)
		withdrawal := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 100),
			RequestedTimestamp: requestedAt,
			AvailableTimestamp: requestedAt.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal)

		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, signer, sdk.NewInt64Coin("utia", 0))
		suite.NoError(err)

		got, found := suite.keeper.GetWithdrawal(suite.ctx, signer, requestedAt)
		suite.True(found)
		suite.Equal(sdk.NewInt64Coin("utia", 100), got.Amount)

		// cleanup
		suite.keeper.DeleteWithdrawal(suite.ctx, got)
	})

	suite.T().Run("error when withdrawals do not cover shortfall", func(t *testing.T) {
		requestedAt := baseTime.Add(5 * time.Hour)
		withdrawal := types.Withdrawal{
			Signer:             signer,
			Amount:             sdk.NewInt64Coin("utia", 100),
			RequestedTimestamp: requestedAt,
			AvailableTimestamp: requestedAt.Add(params.WithdrawalDelay),
		}
		suite.keeper.SetWithdrawal(suite.ctx, withdrawal)

		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, signer, sdk.NewInt64Coin("utia", 200))
		suite.Error(err)
		suite.Contains(err.Error(), "do not cover the shortfall")
	})

	suite.T().Run("error when no withdrawals exist", func(t *testing.T) {
		unknownSigner := "celestia1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq0fr2sh"
		err := suite.keeper.ReduceWithdrawalsForPayment(suite.ctx, unknownSigner, sdk.NewInt64Coin("utia", 100))
		suite.Error(err)
		suite.Contains(err.Error(), "do not cover the shortfall")
	})
}

func (suite *KeeperTestSuite) TestProcessedPayment() {
	created := suite.ctx.BlockTime().Add(-time.Minute)

	suite.T().Run("keeper should return false for non-existent processed payment", func(t *testing.T) {
		_, found := suite.keeper.GetProcessedPayment(suite.ctx, created, []byte("test-hash"))
		suite.False(found)
	})

	suite.T().Run("keeper should set and get processed payment", func(t *testing.T) {
		want := types.ProcessedPayment{
			PaymentPromiseHash: []byte("test-hash"),
			ProcessedAt:        suite.ctx.BlockTime(),
			CreationTimestamp:  created,
		}
		suite.keeper.SetProcessedPayment(suite.ctx, want)

		got, found := suite.keeper.GetProcessedPayment(suite.ctx, created, []byte("test-hash"))
		suite.True(found)
		suite.Equal(want, got)
		// The creation time is part of the key.
		_, found = suite.keeper.GetProcessedPayment(suite.ctx, created.Add(time.Nanosecond), []byte("test-hash"))
		suite.False(found)
	})

	suite.T().Run("isPaymentProcessed should return false for non-existent payment promise", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.False(suite.keeper.IsPaymentPromiseProcessed(suite.ctx, &paymentPromise))
	})

	suite.T().Run("isPaymentProcessed should return true for existing payment promise", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		pp := fibre.PaymentPromise{}
		err := pp.FromProto(&paymentPromise)
		suite.NoError(err)
		paymentPromiseHash, err := pp.Hash()
		suite.NoError(err)

		suite.keeper.SetProcessedPayment(suite.ctx, types.ProcessedPayment{
			PaymentPromiseHash: paymentPromiseHash,
			ProcessedAt:        suite.ctx.BlockTime(),
			CreationTimestamp:  paymentPromise.CreationTimestamp,
		})

		suite.True(suite.keeper.IsPaymentPromiseProcessed(suite.ctx, &paymentPromise))
	})

	suite.T().Run("keeper should reject short index keys", func(t *testing.T) {
		// Keys written by the keeper are never this short, but parsing
		// one must return an error rather than panic in BeginBlocker.
		shortKeys := [][]byte{
			nil,
			{},
			append(bytes.Clone(types.WithdrawalsByAvailableKeyPrefix), '2'),
		}
		for _, key := range shortKeys {
			suite.NotPanics(func() {
				_, _, _, err := suite.keeper.ParseWithdrawalsByAvailableKey(key)
				suite.Error(err, "withdrawal key %x", key)
			})
		}
	})
}

func (suite *KeeperTestSuite) TestQueryIsPaymentProcessed() {
	created := suite.ctx.BlockTime().Add(-time.Minute)
	hash := []byte("query-hash")
	suite.keeper.SetProcessedPayment(suite.ctx, types.ProcessedPayment{PaymentPromiseHash: hash, ProcessedAt: suite.ctx.BlockTime(), CreationTimestamp: created})

	_, err := suite.keeper.IsPaymentProcessed(suite.ctx, &types.QueryIsPaymentProcessedRequest{PromiseHash: hash})
	suite.Equal(codes.InvalidArgument, status.Code(err), "creation timestamp is required")

	resp, err := suite.keeper.IsPaymentProcessed(suite.ctx, &types.QueryIsPaymentProcessedRequest{PromiseHash: hash, CreationTimestamp: &created})
	suite.Require().NoError(err)
	suite.True(resp.Found)
	suite.True(resp.ProcessedAt.Equal(suite.ctx.BlockTime()))

	other := created.Add(time.Second)
	resp, err = suite.keeper.IsPaymentProcessed(suite.ctx, &types.QueryIsPaymentProcessedRequest{PromiseHash: hash, CreationTimestamp: &other})
	suite.Require().NoError(err)
	suite.False(resp.Found)
	suite.Nil(resp.ProcessedAt)
}

func (suite *KeeperTestSuite) TestProcessedPaymentKeyOrder() {
	// Keys sort by creation time first, at nanosecond precision, so pruning can
	// iterate from the start of the prefix.
	base := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	keys := [][]byte{
		types.ProcessedPaymentKey(base, bytes.Repeat([]byte{0xff}, 32)),
		types.ProcessedPaymentKey(base.Add(time.Nanosecond), bytes.Repeat([]byte{0x00}, 32)),
		types.ProcessedPaymentKey(base.Add(time.Second), bytes.Repeat([]byte{0x00}, 32)),
		types.ProcessedPaymentKey(base.Add(48*time.Hour), bytes.Repeat([]byte{0x00}, 32)),
	}
	for i := 1; i < len(keys); i++ {
		suite.Negative(bytes.Compare(keys[i-1], keys[i]), "key %d", i)
	}
	// The zone of the timestamp does not change the key.
	suite.Equal(types.ProcessedPaymentKey(base, []byte("h")), types.ProcessedPaymentKey(base.In(time.FixedZone("x", 3600)), []byte("h")))
}

func (suite *KeeperTestSuite) TestLegacyProcessedPayments() {
	paymentPromise := suite.createPaymentPromise()
	pp := fibre.PaymentPromise{}
	suite.Require().NoError(pp.FromProto(&paymentPromise))
	hash, err := pp.Hash()
	suite.Require().NoError(err)
	legacy := types.ProcessedPayment{PaymentPromiseHash: hash, ProcessedAt: suite.ctx.BlockTime()}

	// A legacy entry carries no creation time; duplicate checks and queries find it by hash.
	store := suite.ctx.KVStore(suite.storeKey)
	store.Set(types.LegacyProcessedPaymentsByHashKey(hash), suite.cdc.MustMarshal(&legacy))
	store.Set(types.LegacyProcessedPaymentsByTimeKey(legacy.ProcessedAt, hash), suite.cdc.MustMarshal(&legacy))
	suite.True(suite.keeper.IsPaymentPromiseProcessed(suite.ctx, &paymentPromise))
	got, found := suite.keeper.GetProcessedPayment(suite.ctx, paymentPromise.CreationTimestamp, hash)
	suite.True(found)
	suite.Equal(legacy.ProcessedAt, got.ProcessedAt)
}

// validatePaymentPromise runs the stateless and stateful checks a payment
// promise faces, in the order the message server applies them.
func (suite *KeeperTestSuite) validatePaymentPromise(promise *types.PaymentPromise) error {
	pp := fibre.PaymentPromise{}
	if err := pp.FromProto(promise); err != nil {
		return err
	}
	if err := suite.keeper.ValidatePromiseStateless(&pp); err != nil {
		return err
	}
	_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, promise)
	return err
}

func (suite *KeeperTestSuite) TestValidatePaymentPromise() {
	suite.T().Run("valid payment promise should pass validation", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)
		suite.NoError(suite.validatePaymentPromise(&paymentPromise))
	})

	suite.T().Run("invalid payment promise format should fail", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		paymentPromise.Namespace = make([]byte, 10) // Invalid size (should be 29)
		pp := fibre.PaymentPromise{}
		suite.Error(pp.FromProto(&paymentPromise))
	})

	suite.T().Run("invalid payment promise should fail validation", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		paymentPromise.BlobSize = 0 // Invalid: zero blob size

		err := suite.validatePaymentPromise(&paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "upload size must be positive")
	})

	suite.T().Run("already processed payment promise should fail", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		// Mark payment promise as already processed
		pp := fibre.PaymentPromise{}
		err := pp.FromProto(&paymentPromise)
		suite.NoError(err)

		promiseHash, err := pp.Hash()
		suite.NoError(err)
		processedPayment := types.ProcessedPayment{
			PaymentPromiseHash: promiseHash,
			ProcessedAt:        suite.ctx.BlockTime(),
			CreationTimestamp:  paymentPromise.CreationTimestamp,
		}
		suite.keeper.SetProcessedPayment(suite.ctx, processedPayment)

		// Validate should fail because it's already processed
		err = suite.validatePaymentPromise(&paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "payment promise has already been processed")
	})

	suite.T().Run("escrow account not found should fail", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()

		// Validate should fail because escrow account doesn't exist
		err := suite.validatePaymentPromise(&paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "escrow account not found for signer")
	})

	suite.T().Run("insufficient balance should fail", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()

		signerAddr := sdk.AccAddress(paymentPromise.SignerPublicKey.Address())
		signerAddrStr := signerAddr.String()

		// Create escrow account with insufficient balance
		paymentUtia := types.PaymentAmount(paymentPromise.BlobSize).Amount.Int64()
		requiredAmount := sdk.NewInt64Coin("utia", paymentUtia)
		insufficientBalance := sdk.NewInt64Coin("utia", paymentUtia-1) // Less than required

		escrowAccount := types.EscrowAccount{
			Signer:           signerAddrStr,
			Balance:          insufficientBalance,
			AvailableBalance: insufficientBalance,
		}
		suite.keeper.SetEscrowAccount(suite.ctx, escrowAccount)

		// Validate should fail because of insufficient balance
		err := suite.validatePaymentPromise(&paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "insufficient balance in escrow account")
		suite.Contains(err.Error(), fmt.Sprintf("required: %v", requiredAmount))
		suite.Contains(err.Error(), fmt.Sprintf("balance: %v", insufficientBalance))
	})
}

func (suite *KeeperTestSuite) TestValidatePaymentPromiseStateful() {
	suite.T().Run("exact payment is independent of local gas price", func(t *testing.T) {
		promise := suite.createPaymentPromise()
		payment := types.PaymentAmount(promise.BlobSize)
		signer := sdk.AccAddress(promise.SignerPublicKey.Address()).String()
		suite.keeper.SetEscrowAccount(suite.ctx, types.EscrowAccount{
			Signer: signer, Balance: payment, AvailableBalance: payment,
		})
		for _, price := range []string{"0.001utia", "1utia"} {
			prices, err := sdk.ParseDecCoins(price)
			suite.Require().NoError(err)
			ctx := suite.ctx.WithMinGasPrices(prices)
			_, err = suite.keeper.ValidatePaymentPromiseStateful(ctx, &promise)
			suite.NoError(err)
			_, err = suite.keeper.ValidatePaymentPromiseStatefulForTimeout(ctx, &promise)
			suite.NoError(err)
		}
	})

	suite.T().Run("payment promise within clock-skew tolerance should be accepted", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		// A timestamp slightly in the future (within skew) is accepted to absorb clock drift.
		paymentPromise.CreationTimestamp = suite.ctx.BlockTime().Add(1 * time.Minute)

		expirationTime, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.NoError(err)
		wantTime := paymentPromise.CreationTimestamp.Add(suite.keeper.GetParams(suite.ctx).PaymentPromiseTimeout)
		suite.Equal(wantTime, expirationTime)
	})

	suite.T().Run("payment promise dated beyond clock-skew tolerance should be rejected", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		// A far-future timestamp would slide the timeout window past the
		// withdrawal-execution point, so it must be rejected.
		paymentPromise.CreationTimestamp = suite.ctx.BlockTime().Add(1 * time.Hour)

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "creation_timestamp")
		suite.Contains(err.Error(), "must not be after")
	})

	suite.T().Run("payment promise with timestamp before withdrawal delay should be rejected", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		params := suite.keeper.GetParams(suite.ctx)
		currentTime := suite.ctx.BlockTime()

		// Set creation timestamp to be older than (currentTime - withdrawalDelay)
		// This means it's too old and should be rejected
		paymentPromise.CreationTimestamp = currentTime.Add(-params.WithdrawalDelay).Add(-1 * time.Second)

		// Validate should fail because creation timestamp is too old
		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "creation_timestamp")
		suite.Contains(err.Error(), "too old")
		suite.Contains(err.Error(), "freshness cutoff")
	})

	suite.T().Run("payment promise with height within window should be accepted", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		currentHeight := suite.ctx.BlockHeight()
		// Set height to be within the window (e.g., 50 blocks back)
		paymentPromise.Height = currentHeight - 50

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.NoError(err)
	})

	suite.T().Run("payment promise with height too far in past should be rejected", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		params := suite.keeper.GetParams(suite.ctx)
		currentHeight := suite.ctx.BlockHeight()
		// Set height to be beyond the window
		paymentPromise.Height = currentHeight - int64(params.PaymentPromiseHeightWindow) - 1

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "too far in the past")
	})

	suite.T().Run("payment promise with height more than 1 block ahead should be rejected", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		currentHeight := suite.ctx.BlockHeight()
		// Set height to be 2 blocks ahead
		paymentPromise.Height = currentHeight + 2

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "too far in the future")
	})

	suite.T().Run("payment promise with height exactly at currentHeight + 1 should be accepted", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		currentHeight := suite.ctx.BlockHeight()
		// Set height to be exactly 1 block ahead
		paymentPromise.Height = currentHeight + 1

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.NoError(err)
	})

	suite.T().Run("payment promise with height at currentHeight should be accepted", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		currentHeight := suite.ctx.BlockHeight()
		// Set height to be exactly at current height
		paymentPromise.Height = currentHeight

		_, err := suite.keeper.ValidatePaymentPromiseStateful(suite.ctx, &paymentPromise)
		suite.NoError(err)
	})
}

func (suite *KeeperTestSuite) TestValidatePaymentPromiseQueryReturnsShardRetention() {
	suite.T().Run("valid promise response carries the on-chain shard retention", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		resp, err := suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: paymentPromise})
		suite.NoError(err)
		suite.True(resp.IsValid)
		suite.Equal(suite.keeper.GetParams(suite.ctx).ShardRetention, resp.ShardRetention)
	})
}

// The query is public, so a malformed promise must return an error instead of
// panicking in the stateful checks.
func (suite *KeeperTestSuite) TestValidatePaymentPromiseQueryRejectsMalformedPromise() {
	suite.T().Run("signer public key of the wrong length", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)
		paymentPromise.SignerPublicKey.Key = []byte{1, 2, 3}

		request := &types.QueryValidatePaymentPromiseRequest{Promise: paymentPromise}
		suite.NotPanics(func() {
			_, err := suite.keeper.ValidatePaymentPromise(suite.ctx, request)
			suite.Equal(codes.InvalidArgument, status.Code(err))
		})
	})
}

// twoPromisesFundedForOne returns two distinct promises from the same signer
// whose escrow account is funded for exactly one of them, i.e. the second
// promise is a double-spend attempt.
func (suite *KeeperTestSuite) twoPromisesFundedForOne() (types.PaymentPromise, types.PaymentPromise) {
	privKey := secp256k1.GenPrivKey()
	pubKey := *privKey.PubKey().(*secp256k1.PubKey)

	newPromise := func(commitmentByte byte) types.PaymentPromise {
		p := types.PaymentPromise{
			ChainId:           "test-chain",
			Height:            suite.ctx.BlockHeight(),
			Namespace:         share.MustNewV0Namespace(bytes.Repeat([]byte{0x1}, share.NamespaceVersionZeroIDSize)).Bytes(),
			BlobSize:          uint32(1000),
			BlobVersion:       0,
			Commitment:        bytes.Repeat([]byte{commitmentByte}, 32),
			CreationTimestamp: time.Now().UTC().Truncate(time.Second),
			SignerPublicKey:   pubKey,
			Signature:         make([]byte, 64),
		}
		return *suite.signPaymentPromise(&p, privKey)
	}

	promise1 := newPromise(0x01)
	promise2 := newPromise(0x02)
	suite.createEscrowAccount(promise1)
	return promise1, promise2
}

// TestValidatePaymentPromiseWithoutCacheAllowsDoubleSpend is a negative control:
// it documents the double-spend window that the cache exists to close. Without
// the cache, two promises from a signer funded for only one both pass validation.
func (suite *KeeperTestSuite) TestValidatePaymentPromiseWithoutCacheAllowsDoubleSpend() {
	promise1, promise2 := suite.twoPromisesFundedForOne()

	_, err := suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise1})
	suite.NoError(err)

	// The second promise also passes: neither validation reserved the balance.
	_, err = suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise2})
	suite.NoError(err)
}

func (suite *KeeperTestSuite) TestValidatePaymentPromiseCacheRejectsDoubleSpend() {
	// Rebuild the keeper with the promise cache enabled; it shares the same store.
	suite.keeper = keeper.NewKeeper(suite.cdc, suite.storeKey, suite.bankKeeper, suite.stakingKeeper, &MockAccountKeeper{}, suite.authority, true, nil)

	promise1, promise2 := suite.twoPromisesFundedForOne()

	_, err := suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise1})
	suite.NoError(err)

	// A second concurrent promise from the same signer exceeds the reserved budget.
	_, err = suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise2})
	suite.Error(err)
	suite.Equal(codes.ResourceExhausted, status.Code(err))

	// Re-submitting the first promise is idempotent (already reserved).
	_, err = suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise1})
	suite.NoError(err)
}

// TestValidatePaymentPromiseRejectsPinnedHeight checks that a request with a
// block height header is refused before it reserves anything in the cache.
func (suite *KeeperTestSuite) TestValidatePaymentPromiseRejectsPinnedHeight() {
	suite.keeper = keeper.NewKeeper(suite.cdc, suite.storeKey, suite.bankKeeper, suite.stakingKeeper, &MockAccountKeeper{}, suite.authority, true, nil)

	promise1, promise2 := suite.twoPromisesFundedForOne()

	pinned := metadata.NewIncomingContext(suite.ctx, metadata.Pairs(grpctypes.GRPCBlockHeightHeader, fmt.Sprint(suite.ctx.BlockHeight())))
	_, err := suite.keeper.ValidatePaymentPromise(pinned, &types.QueryValidatePaymentPromiseRequest{Promise: promise1})
	suite.Equal(codes.InvalidArgument, status.Code(err))

	// Nothing was reserved, so the other promise still fits a budget funded for one.
	unpinned := metadata.NewIncomingContext(suite.ctx, metadata.MD{})
	_, err = suite.keeper.ValidatePaymentPromise(unpinned, &types.QueryValidatePaymentPromiseRequest{Promise: promise2})
	suite.NoError(err)
}

// TestValidatePaymentPromiseRecordsNothing pins that the query never writes
// the shared signature cache. The endpoint is public, so entries written here
// could evict the entries the transaction path relies on.
func (suite *KeeperTestSuite) TestValidatePaymentPromiseRecordsNothing() {
	cache := newCountingSigCache()
	suite.keeper = keeper.NewKeeper(suite.cdc, suite.storeKey, suite.bankKeeper, suite.stakingKeeper, &MockAccountKeeper{}, suite.authority, true, cache)

	promise1, promise2 := suite.twoPromisesFundedForOne()

	_, err := suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise1})
	suite.NoError(err)

	_, err = suite.keeper.ValidatePaymentPromise(suite.ctx, &types.QueryValidatePaymentPromiseRequest{Promise: promise2})
	suite.Equal(codes.ResourceExhausted, status.Code(err))

	suite.Zero(cache.adds)
	suite.Empty(cache.entries)
}

func (suite *KeeperTestSuite) TestValidatePaymentPromiseStatefulForTimeout() {
	suite.T().Run("timeout mechanism should accept promise height outside window", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		params := suite.keeper.GetParams(suite.ctx)
		currentHeight := suite.ctx.BlockHeight()
		// Set height to be far beyond the window
		paymentPromise.Height = currentHeight - int64(params.PaymentPromiseHeightWindow) - 100

		// Set creation timestamp to be old enough that it's expired
		paymentPromise.CreationTimestamp = suite.ctx.BlockTime().Add(-params.PaymentPromiseTimeout).Add(-1 * time.Hour)

		// ValidatePaymentPromiseStatefulForTimeout should accept it (height validation is skipped)
		_, err := suite.keeper.ValidatePaymentPromiseStatefulForTimeout(suite.ctx, &paymentPromise)
		suite.NoError(err)
	})

	suite.T().Run("timeout mechanism should reject a future-dated promise", func(t *testing.T) {
		paymentPromise := suite.createPaymentPromise()
		suite.createEscrowAccount(paymentPromise)

		// The future-timestamp upper bound applies on the timeout path too, so a
		// future-dated promise cannot be settled via timeout either.
		paymentPromise.CreationTimestamp = suite.ctx.BlockTime().Add(1 * time.Hour)

		_, err := suite.keeper.ValidatePaymentPromiseStatefulForTimeout(suite.ctx, &paymentPromise)
		suite.Error(err)
		suite.Contains(err.Error(), "must not be after")
	})
}

// createPaymentPromise creates a properly signed and valid payment promise for testing
func (suite *KeeperTestSuite) createPaymentPromise() types.PaymentPromise {
	privKey := secp256k1.GenPrivKey()
	pubKey := privKey.PubKey()
	signerPublicKey := *pubKey.(*secp256k1.PubKey)

	paymentPromise := types.PaymentPromise{
		ChainId:           "test-chain",
		Height:            int64(100),
		Namespace:         share.MustNewV0Namespace(bytes.Repeat([]byte{0x1}, share.NamespaceVersionZeroIDSize)).Bytes(),
		BlobSize:          uint32(1000),
		BlobVersion:       0,
		Commitment:        make([]byte, 32),
		CreationTimestamp: time.Now().UTC().Truncate(time.Second),
		SignerPublicKey:   signerPublicKey,
		Signature:         make([]byte, 64),
	}

	paymentPromise = *suite.signPaymentPromise(&paymentPromise, privKey)
	return paymentPromise
}

// createEscrowAccount creates an escrow account for the given payment promise with sufficient balance
func (suite *KeeperTestSuite) createEscrowAccount(paymentPromise types.PaymentPromise) {
	signerAddr := sdk.AccAddress(paymentPromise.SignerPublicKey.Address())
	signerAddrStr := signerAddr.String()
	extraBalance := int64(1000)

	paymentUtia := types.PaymentAmount(paymentPromise.BlobSize).Amount.Int64()
	availableBalance := sdk.NewInt64Coin("utia", paymentUtia+extraBalance)

	escrowAccount := types.EscrowAccount{
		Signer:           signerAddrStr,
		Balance:          availableBalance,
		AvailableBalance: availableBalance,
	}
	suite.keeper.SetEscrowAccount(suite.ctx, escrowAccount)
}

func (suite *KeeperTestSuite) signPaymentPromise(paymentPromise *types.PaymentPromise, privKey *secp256k1.PrivKey) *types.PaymentPromise {
	pp := fibre.PaymentPromise{}
	err := pp.FromProto(paymentPromise)
	suite.NoError(err)

	signBytes, err := pp.SignBytes()
	suite.NoError(err)

	signature, err := privKey.Sign(signBytes)
	suite.NoError(err)
	paymentPromise.Signature = signature
	return paymentPromise
}
