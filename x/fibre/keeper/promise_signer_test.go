package keeper_test

import (
	"context"
	"testing"

	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/keeper"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	cryptotypes "github.com/cosmos/cosmos-sdk/crypto/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	"github.com/stretchr/testify/require"
)

// countingAccountKeeper is a MockAccountKeeper that counts reads.
type countingAccountKeeper struct {
	MockAccountKeeper
	reads int
}

func (c *countingAccountKeeper) GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI {
	c.reads++
	return c.MockAccountKeeper.GetAccount(ctx, addr)
}

func withAppVersion(ctx sdk.Context, appVersion uint64) sdk.Context {
	return ctx.WithConsensusParams(cmtproto.ConsensusParams{Version: &cmtproto.VersionParams{App: appVersion}})
}

// TestPromiseSigner covers which account a promise charges and whether its
// key may sign for that account, before and after accounts can change keys.
func (suite *KeeperTestSuite) TestPromiseSigner() {
	type setup struct {
		// accountKey is the key stored on the escrow account; nil stores no
		// account, and an account without a key when accountExists is set.
		accountKey    func(promiseKey cryptotypes.PubKey) cryptotypes.PubKey
		accountExists bool
		// explicit sets signer_address to a fresh address, or to the
		// address of the promise key when sameAsKey is set.
		explicit  bool
		sameAsKey bool
	}
	ownKey := func(pk cryptotypes.PubKey) cryptotypes.PubKey { return pk }
	otherKey := func(cryptotypes.PubKey) cryptotypes.PubKey { return secp256k1.GenPrivKey().PubKey() }

	const query = 0 // query contexts carry no consensus params
	testCases := []struct {
		name       string
		appVersion uint64
		setup      setup
		wantErr    string
		wantReads  int
	}{
		{name: "v12 legacy promise reads no account", appVersion: 12, setup: setup{accountKey: otherKey, accountExists: true}},
		{name: "v12 signer address is rejected", appVersion: 12, setup: setup{accountKey: ownKey, accountExists: true, explicit: true}, wantErr: "not supported before app version"},
		{name: "legacy promise without an account", appVersion: appconsts.KeyRotationAppVersion, setup: setup{}, wantReads: 1},
		{name: "legacy promise from an account without a key", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountExists: true}, wantReads: 1},
		{name: "legacy promise from the account's key", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountKey: ownKey, accountExists: true}, wantReads: 1},
		{name: "legacy promise from a key the account replaced", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountKey: otherKey, accountExists: true}, wantErr: "not the current public key", wantReads: 1},
		{name: "signer address of an account using the key", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountKey: ownKey, accountExists: true, explicit: true}, wantReads: 1},
		{name: "signer address of an account using another key", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountKey: otherKey, accountExists: true, explicit: true}, wantErr: "not the current public key", wantReads: 1},
		{name: "signer address of an account without a key", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountExists: true, explicit: true}, wantErr: "has no public key", wantReads: 1},
		{name: "signer address of a missing account", appVersion: appconsts.KeyRotationAppVersion, setup: setup{explicit: true}, wantErr: "has no public key", wantReads: 1},
		{name: "signer address equal to the key's address", appVersion: appconsts.KeyRotationAppVersion, setup: setup{accountKey: ownKey, accountExists: true, explicit: true, sameAsKey: true}, wantErr: "leave it empty"},
		{name: "query: legacy promise from a key the account replaced", appVersion: query, setup: setup{accountKey: otherKey, accountExists: true}, wantErr: "not the current public key", wantReads: 1},
		{name: "query: signer address of an account using the key", appVersion: query, setup: setup{accountKey: ownKey, accountExists: true, explicit: true}, wantReads: 1},
		{name: "query: signer address equal to the key's address", appVersion: query, setup: setup{accountKey: ownKey, accountExists: true, explicit: true, sameAsKey: true}, wantErr: "leave it empty"},
	}

	for _, tc := range testCases {
		suite.T().Run(tc.name, func(t *testing.T) {
			priv := secp256k1.GenPrivKey()
			promise := suite.createPaymentPromise()
			promise.SignerPublicKey = *priv.PubKey().(*secp256k1.PubKey)
			escrow := sdk.AccAddress(priv.PubKey().Address())
			if tc.setup.explicit {
				if !tc.setup.sameAsKey {
					escrow = sdk.AccAddress(secp256k1.GenPrivKey().PubKey().Address())
				}
				promise.SignerAddress = escrow.String()
			}
			promise = *suite.signPaymentPromise(&promise, priv)

			accounts := &countingAccountKeeper{MockAccountKeeper: MockAccountKeeper{Accounts: map[string]sdk.AccountI{}}}
			if tc.setup.accountExists {
				var pk cryptotypes.PubKey
				if tc.setup.accountKey != nil {
					pk = tc.setup.accountKey(priv.PubKey())
				}
				accounts.Accounts[escrow.String()] = authtypes.NewBaseAccount(escrow, pk, 1, 0)
			}
			k := keeper.NewKeeper(suite.cdc, suite.storeKey, suite.bankKeeper, suite.stakingKeeper, accounts, suite.authority, false, nil)
			payment := types.PaymentAmount(promise.BlobSize)
			k.SetEscrowAccount(suite.ctx, types.EscrowAccount{Signer: escrow.String(), Balance: payment, AvailableBalance: payment})

			ctx := suite.ctx
			if tc.appVersion != query {
				ctx = withAppVersion(ctx, tc.appVersion)
			}
			_, err := k.ValidatePaymentPromiseStateful(ctx, &promise)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantReads, accounts.reads)

			_, timeoutErr := k.ValidatePaymentPromiseStatefulForTimeout(ctx, &promise)
			require.Equal(t, err == nil, timeoutErr == nil, "the timeout path must follow the same rules")
		})
	}
}

// The promise signer's account is read without gas: its length changes with
// the account sequence, which later txs of a block can move between the
// proposal and FinalizeBlock.
func (suite *KeeperTestSuite) TestPromiseSignerGasIndependentOfAccountSequence() {
	priv := secp256k1.GenPrivKey()
	promise := suite.createPaymentPromise()
	promise.SignerPublicKey = *priv.PubKey().(*secp256k1.PubKey)
	promise = *suite.signPaymentPromise(&promise, priv)
	addr := sdk.AccAddress(priv.PubKey().Address())

	gasFor := func(sequence uint64) uint64 {
		accounts := &meteredAccountKeeper{MockAccountKeeper{Accounts: map[string]sdk.AccountI{addr.String(): authtypes.NewBaseAccount(addr, priv.PubKey(), 1, sequence)}}}
		k := keeper.NewKeeper(suite.cdc, suite.storeKey, suite.bankKeeper, suite.stakingKeeper, accounts, suite.authority, false, nil)
		payment := types.PaymentAmount(promise.BlobSize)
		k.SetEscrowAccount(suite.ctx, types.EscrowAccount{Signer: addr.String(), Balance: payment, AvailableBalance: payment})
		ctx := withAppVersion(suite.ctx, appconsts.KeyRotationAppVersion).WithGasMeter(storetypes.NewInfiniteGasMeter())
		_, err := k.ValidatePaymentPromiseStateful(ctx, &promise)
		suite.Require().NoError(err)
		return ctx.GasMeter().GasConsumed()
	}
	suite.Require().Equal(gasFor(127), gasFor(128))
}

// meteredAccountKeeper charges gas per byte of the account read, as a store
// read does.
type meteredAccountKeeper struct {
	MockAccountKeeper
}

func (m *meteredAccountKeeper) GetAccount(ctx context.Context, addr sdk.AccAddress) sdk.AccountI {
	acc := m.MockAccountKeeper.GetAccount(ctx, addr)
	if sized, ok := acc.(interface{ Size() int }); ok {
		sdk.UnwrapSDKContext(ctx).GasMeter().ConsumeGas(uint64(sized.Size()), "read account")
	}
	return acc
}
