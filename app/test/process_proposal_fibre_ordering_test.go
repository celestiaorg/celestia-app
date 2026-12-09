package app_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/app"
	"github.com/celestiaorg/celestia-app/v12/app/encoding"
	"github.com/celestiaorg/celestia-app/v12/fibre"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v12/test/util"
	"github.com/celestiaorg/celestia-app/v12/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/stretchr/testify/require"
)

// newSignedPaymentPromiseTimeoutTx builds a signed MsgPaymentPromiseTimeout tx
// for an expired, owner-signed promise on the account's escrow.
func newSignedPaymentPromiseTimeoutTx(t *testing.T, signer *user.Signer, account string, creation time.Time) []byte {
	t.Helper()
	ownerPub := signer.Account(account).PubKey().(*secp256k1.PubKey)
	promise := fibretypes.PaymentPromise{
		ChainId:           testutil.ChainID,
		Height:            1,
		Namespace:         share.MustNewV0Namespace(bytes.Repeat([]byte{0x2}, share.NamespaceVersionZeroIDSize)).Bytes(),
		BlobSize:          100,
		BlobVersion:       0,
		Commitment:        make([]byte, 32),
		CreationTimestamp: creation.Truncate(time.Second),
		SignerPublicKey:   *ownerPub,
		Signature:         make([]byte, 64),
	}

	pp := fibre.PaymentPromise{}
	require.NoError(t, pp.FromProto(&promise))
	signBytes, err := pp.SignBytes()
	require.NoError(t, err)
	promise.Signature, _, err = signer.Keyring().Sign(account, signBytes, signing.SignMode_SIGN_MODE_DIRECT)
	require.NoError(t, err)

	msg := &fibretypes.MsgPaymentPromiseTimeout{
		Signer:         sdk.AccAddress(ownerPub.Address()).String(),
		PaymentPromise: promise,
	}
	txBytes, _, err := signer.CreateTx([]sdk.Msg{msg}, user.SetGasLimit(1_000_000), user.SetFee(4_000))
	require.NoError(t, err)
	return txBytes
}

// TestProcessProposalMaturingWithdrawalThenPayForFibre guards PROTOCO-2429: a
// withdrawal paid out by the BeginBlocker debits escrow before any tx, so a
// pay-for-fibre it leaves underfunded must be rejected.
func TestProcessProposalMaturingWithdrawalThenPayForFibre(t *testing.T) {
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := testfactory.GenerateAccounts(2)
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	newSigner := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)

	payment := fibretypes.PaymentAmount(100).Amount.Int64()
	// accounts[0]: one payment, all locked in a matured withdrawal -> the payout
	// drains the escrow and the pay-for-fibre can no longer settle.
	// accounts[1]: two payments, one locked -> one payment survives the payout so
	// the pay-for-fibre still settles.
	seedMaturedWithdrawal(t, testApp, testfactory.GetAddress(kr, accounts[0]), payment, payment)
	seedMaturedWithdrawal(t, testApp, testfactory.GetAddress(kr, accounts[1]), 2*payment, payment)

	pff0 := newSignedPayForFibreTx(t, newSigner(0), accounts[0], true)
	pff1 := newSignedPayForFibreTx(t, newSigner(1), accounts[1], true)

	tests := []struct {
		name           string
		txs            [][]byte
		expectedStatus abci.ResponseProcessProposal_ProposalStatus
	}{
		{
			name:           "reject: matured withdrawal drains escrow below the charge",
			txs:            [][]byte{pff0},
			expectedStatus: abci.ResponseProcessProposal_REJECT,
		},
		{
			name:           "accept: escrow still covers the charge after the payout",
			txs:            [][]byte{pff1},
			expectedStatus: abci.ResponseProcessProposal_ACCEPT,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := testApp.ProcessProposal(processProposalRequest(t, testApp, tc.txs))
			require.NoError(t, err)
			require.Equal(t, tc.expectedStatus, resp.Status)
		})
	}
}

// seedMaturedWithdrawal seeds an escrow holding balance coins with amount of
// them locked in a withdrawal that is already available, so the next
// BeginBlocker pays it out and lowers the balance by amount.
func seedMaturedWithdrawal(t *testing.T, testApp *app.App, owner sdk.AccAddress, balance, amount int64) {
	t.Helper()
	ctx := testApp.NewUncachedContext(false, cmtproto.Header{
		ChainID: testutil.ChainID,
		Height:  testApp.LastBlockHeight(),
		Time:    time.Now(),
	})
	coins := sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, balance))
	require.NoError(t, testApp.BankKeeper.SendCoinsFromAccountToModule(ctx, owner, fibretypes.ModuleName, coins))
	testApp.FibreKeeper.SetEscrowAccount(ctx, fibretypes.EscrowAccount{
		Signer:           owner.String(),
		Balance:          sdk.NewInt64Coin(appconsts.BondDenom, balance),
		AvailableBalance: sdk.NewInt64Coin(appconsts.BondDenom, balance-amount),
	})
	testApp.FibreKeeper.SetWithdrawal(ctx, fibretypes.Withdrawal{
		Signer:             owner.String(),
		Amount:             sdk.NewInt64Coin(appconsts.BondDenom, amount),
		RequestedTimestamp: time.Now().Add(-48 * time.Hour),
		AvailableTimestamp: time.Now().Add(-24 * time.Hour),
	})
}
