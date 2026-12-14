package app_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/blobfactory"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	"github.com/cosmos/cosmos-sdk/crypto/keys/secp256k1"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/tx/signing"
	"github.com/stretchr/testify/require"
)

// escrowConflictFixture has funded escrows for "alice" and "carol", and a
// funded "bob" with no escrow.
type escrowConflictFixture struct {
	testApp   *app.App
	signers   func(int) *user.Signer
	addrs     map[string]sdk.AccAddress
	blockTime time.Time
}

func newEscrowConflictFixture(t *testing.T) escrowConflictFixture {
	t.Helper()
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := []string{"alice", "bob", "carol"}
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	addrs := map[string]sdk.AccAddress{}
	for _, acc := range accounts {
		addrs[acc] = testfactory.GetAddress(kr, acc)
	}
	seedFibreEscrow(t, testApp, addrs["alice"], 1_000_000)
	seedFibreEscrow(t, testApp, addrs["carol"], 1_000_000)
	return escrowConflictFixture{
		testApp:   testApp,
		signers:   newSignerFactory(t, kr, enc.TxConfig, accounts, infos),
		addrs:     addrs,
		blockTime: testutil.GenesisTime.Add(time.Duration(testApp.LastBlockHeight()+1) * time.Second),
	}
}

// signedPromise returns a payment promise from account's escrow, created
// age before the next block.
func (fx escrowConflictFixture) signedPromise(t *testing.T, signer *user.Signer, account string, age time.Duration) fibretypes.PaymentPromise {
	t.Helper()
	msg := blobfactory.NewMsgPayForFibre(t, signer.Account(account).PubKey().(*secp256k1.PubKey), testutil.ChainID)
	msg.PaymentPromise.CreationTimestamp = fx.blockTime.Add(-age).Truncate(time.Second)
	pp := fibre.PaymentPromise{}
	require.NoError(t, pp.FromProto(&msg.PaymentPromise))
	signBytes, err := pp.SignBytes()
	require.NoError(t, err)
	msg.PaymentPromise.Signature, _, err = signer.Keyring().Sign(account, signBytes, signing.SignMode_SIGN_MODE_DIRECT)
	require.NoError(t, err)
	return msg.PaymentPromise
}

// tx signs msgs as the account at index.
func (fx escrowConflictFixture) tx(t *testing.T, index int, msgs ...sdk.Msg) []byte {
	t.Helper()
	tx, _, err := fx.signers(index).CreateTx(msgs, user.SetGasLimit(1_000_000), user.SetFee(4_000))
	require.NoError(t, err)
	return tx
}

// TestProcessProposalRejectsEscrowChangeAndPayForFibreOnSameEscrow checks that a
// block cannot both change an escrow and settle a pay-for-fibre tx from it.
// FinalizeBlock runs messages after every ante handler, and plain messages can
// change whether an escrow change succeeds, so the proposal cannot know the
// escrow a settlement will see.
func TestProcessProposalRejectsEscrowChangeAndPayForFibreOnSameEscrow(t *testing.T) {
	coin := sdk.NewInt64Coin(appconsts.BondDenom, 1)
	tests := []struct {
		name   string
		change func(fx escrowConflictFixture, t *testing.T) []byte
		// aliceSigns marks a change signed by alice, the pay-for-fibre signer.
		aliceSigns bool
		want       abci.ResponseProcessProposal_ProposalStatus
	}{
		{
			name: "deposit to the same escrow",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				return fx.tx(t, 0, &fibretypes.MsgDepositToEscrow{Signer: fx.addrs["alice"].String(), Amount: coin})
			},
			aliceSigns: true,
			want:       abci.ResponseProcessProposal_REJECT,
		},
		{
			name: "withdrawal request from the same escrow",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				return fx.tx(t, 0, &fibretypes.MsgRequestWithdrawal{Signer: fx.addrs["alice"].String(), Amount: coin})
			},
			aliceSigns: true,
			want:       abci.ResponseProcessProposal_REJECT,
		},
		{
			name: "timeout of a promise from the same escrow",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				promise := fx.signedPromise(t, fx.signers(0), "alice", 2*time.Hour)
				return fx.tx(t, 1, &fibretypes.MsgPaymentPromiseTimeout{Signer: fx.addrs["bob"].String(), PaymentPromise: promise})
			},
			want: abci.ResponseProcessProposal_REJECT,
		},
		{
			name: "timeout with a forged promise signature",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				promise := fx.signedPromise(t, fx.signers(0), "alice", 2*time.Hour)
				promise.Signature[0] ^= 0xff
				return fx.tx(t, 1, &fibretypes.MsgPaymentPromiseTimeout{Signer: fx.addrs["bob"].String(), PaymentPromise: promise})
			},
			want: abci.ResponseProcessProposal_ACCEPT,
		},
		{
			name: "timeout of a promise that has not timed out",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				promise := fx.signedPromise(t, fx.signers(0), "alice", time.Minute)
				return fx.tx(t, 1, &fibretypes.MsgPaymentPromiseTimeout{Signer: fx.addrs["bob"].String(), PaymentPromise: promise})
			},
			want: abci.ResponseProcessProposal_ACCEPT,
		},
		{
			name: "deposit to another escrow",
			change: func(fx escrowConflictFixture, t *testing.T) []byte {
				return fx.tx(t, 2, &fibretypes.MsgDepositToEscrow{Signer: fx.addrs["carol"].String(), Amount: coin})
			},
			want: abci.ResponseProcessProposal_ACCEPT,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := newEscrowConflictFixture(t)
			change := tc.change(fx, t)
			signer := fx.signers(0)
			if tc.aliceSigns {
				require.NoError(t, signer.IncrementSequence("alice"))
			}
			pff := newSignedPayForFibreTxAt(t, signer, "alice", true, fx.blockTime.Add(-time.Second),
				user.SetGasLimit(1_000_000), user.SetFee(4_000))
			require.Equal(t, tc.want, processProposalStatus(t, fx.testApp, change, pff))
		})
	}
}

// TestPrepareProposalSkipsPayForFibreOnChangedEscrow checks that the proposer
// keeps the escrow change and leaves the pay-for-fibre tx for a later block.
func TestPrepareProposalSkipsPayForFibreOnChangedEscrow(t *testing.T) {
	fx := newEscrowConflictFixture(t)
	deposit := fx.tx(t, 0, &fibretypes.MsgDepositToEscrow{Signer: fx.addrs["alice"].String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1)})
	signer := fx.signers(0)
	require.NoError(t, signer.IncrementSequence("alice"))
	pff := newSignedPayForFibreTxAt(t, signer, "alice", true, fx.blockTime.Add(-time.Second),
		user.SetGasLimit(1_000_000), user.SetFee(4_000))

	resp, err := fx.testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{deposit, pff},
		Height: fx.testApp.LastBlockHeight() + 1,
		Time:   fx.blockTime,
	})
	require.NoError(t, err)
	require.Equal(t, [][]byte{deposit}, resp.Txs)
}

// TestPrepareProposalKeepsPayForFibreBehindFailingTimeout checks that a timeout
// that cannot succeed does not keep pay-for-fibre txs from its escrow out of the
// block. Anyone can send such a timeout for any escrow.
func TestPrepareProposalKeepsPayForFibreBehindFailingTimeout(t *testing.T) {
	fx := newEscrowConflictFixture(t)
	promise := fx.signedPromise(t, fx.signers(0), "alice", 2*time.Hour)
	promise.Signature[0] ^= 0xff
	timeout := fx.tx(t, 1, &fibretypes.MsgPaymentPromiseTimeout{Signer: fx.addrs["bob"].String(), PaymentPromise: promise})
	pff := newSignedPayForFibreTxAt(t, fx.signers(0), "alice", true, fx.blockTime.Add(-time.Second),
		user.SetGasLimit(1_000_000), user.SetFee(4_000))

	resp, err := fx.testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{timeout, pff},
		Height: fx.testApp.LastBlockHeight() + 1,
		Time:   fx.blockTime,
	})
	require.NoError(t, err)
	require.Equal(t, [][]byte{timeout, pff}, resp.Txs)
}

// TestPrepareProposalKeepsOnlyGasLimitsProcessProposalAccepts checks that the
// lowest pay-for-fibre gas limit the proposer keeps also passes
// ProcessProposal, so a tight gas limit cannot get a proposal rejected.
func TestPrepareProposalKeepsOnlyGasLimitsProcessProposalAccepts(t *testing.T) {
	fx := newEscrowConflictFixture(t)
	pffWithGas := func(gas uint64) []byte {
		return newSignedPayForFibreTxAt(t, fx.signers(0), "alice", true, fx.blockTime.Add(-time.Second),
			user.SetGasLimit(gas), user.SetFee(4_000))
	}
	kept := func(gas uint64) bool {
		resp, err := fx.testApp.PrepareProposal(&abci.RequestPrepareProposal{
			Txs:    [][]byte{pffWithGas(gas)},
			Height: fx.testApp.LastBlockHeight() + 1,
			Time:   fx.blockTime,
		})
		require.NoError(t, err)
		return len(resp.Txs) == 1
	}
	// Find the lowest gas limit the proposer keeps.
	lo, hi := uint64(50_000), uint64(1_000_000)
	require.False(t, kept(lo))
	require.True(t, kept(hi))
	for lo+1 < hi {
		mid := (lo + hi) / 2
		if kept(mid) {
			hi = mid
		} else {
			lo = mid
		}
	}
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processProposalStatus(t, fx.testApp, pffWithGas(hi)))
}

// TestPrepareProposalDropsLaterPayForFibreOfFailedSigner checks that when a
// settlement fails, the proposer also drops the signer's later pay-for-fibre
// txs, whose sequences assume the dropped tx.
func TestPrepareProposalDropsLaterPayForFibreOfFailedSigner(t *testing.T) {
	fx := newEscrowConflictFixture(t)
	signer := fx.signers(1)
	// bob relays a promise from "alice", whose escrow cannot pay it, then one
	// from "carol", which can.
	ctx := fx.testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: fx.testApp.LastBlockHeight()})
	escrow, found := fx.testApp.FibreKeeper.GetEscrowAccount(ctx, fx.addrs["alice"].String())
	require.True(t, found)
	escrow.Balance = sdk.NewInt64Coin(appconsts.BondDenom, 0)
	escrow.AvailableBalance = escrow.Balance
	fx.testApp.FibreKeeper.SetEscrowAccount(ctx, escrow)

	relay := func(promiseSigner *user.Signer, account string) []byte {
		promise := fx.signedPromise(t, promiseSigner, account, time.Second)
		pp := fibre.PaymentPromise{}
		require.NoError(t, pp.FromProto(&promise))
		signBytes, err := pp.SignBytes()
		require.NoError(t, err)
		validatorSignature, err := testutil.GenesisValidatorPrivateKey().Sign(signBytes)
		require.NoError(t, err)
		tx, _, err := signer.CreateTx([]sdk.Msg{&fibretypes.MsgPayForFibre{
			Signer:              fx.addrs["bob"].String(),
			PaymentPromise:      promise,
			ValidatorSignatures: [][]byte{validatorSignature},
		}}, user.SetGasLimit(1_000_000), user.SetFee(4_000))
		require.NoError(t, err)
		require.NoError(t, signer.IncrementSequence("bob"))
		return tx
	}
	unpaid := relay(fx.signers(0), "alice")
	paid := relay(fx.signers(2), "carol")

	resp, err := fx.testApp.PrepareProposal(&abci.RequestPrepareProposal{
		Txs:    [][]byte{unpaid, paid},
		Height: fx.testApp.LastBlockHeight() + 1,
		Time:   fx.blockTime,
	})
	require.NoError(t, err)
	require.Empty(t, resp.Txs)
	require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processProposalStatus(t, fx.testApp, resp.Txs...))
}
