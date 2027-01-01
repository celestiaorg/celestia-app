package app_test

import (
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/app/encoding"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	testutil "github.com/celestiaorg/celestia-app/v13/test/util"
	"github.com/celestiaorg/celestia-app/v13/test/util/testfactory"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/celestiaorg/go-square/v4/share"
	abci "github.com/cometbft/cometbft/abci/types"
	cmtproto "github.com/cometbft/cometbft/proto/tendermint/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	"github.com/stretchr/testify/require"
)

// phaseParityFixture holds a funding tx that runs a fibre deposit and a send
// to an unfunded account, plus txs from that account that rely on the send.
type phaseParityFixture struct {
	testApp *app.App
	// blockTime is the chain's clock for the next block, which
	// processProposalStatus also uses.
	blockTime time.Time
	funding   []byte
	blobTx    []byte
	pffTx     []byte
}

// newPhaseParityFixture returns a fixture where "bob" has an escrow but no
// spendable balance. FinalizeBlock runs every ante handler before any message,
// so bob's txs cannot pay fees with coins the funding tx sends him.
func newPhaseParityFixture(t *testing.T) phaseParityFixture {
	t.Helper()
	enc := encoding.MakeConfig(app.ModuleEncodingRegisters...)
	accounts := []string{"alice", "bob"}
	testApp, kr := testutil.SetupTestAppWithGenesisValSet(app.DefaultConsensusParams(), accounts...)
	infos := queryAccountInfo(testApp, accounts, kr)
	signers := newSignerFactory(t, kr, enc.TxConfig, accounts, infos)
	alice, bob := testfactory.GetAddress(kr, "alice"), testfactory.GetAddress(kr, "bob")

	seedFibreEscrow(t, testApp, bob, 1_000_000)
	ctx := testApp.NewUncachedContext(false, cmtproto.Header{ChainID: testutil.ChainID, Height: testApp.LastBlockHeight()})
	require.NoError(t, testApp.BankKeeper.SendCoins(ctx, bob, alice, testApp.BankKeeper.GetAllBalances(ctx, bob)))
	require.True(t, testApp.BankKeeper.GetAllBalances(ctx, bob).IsZero())

	funding, _, err := signers(0).CreateTx([]sdk.Msg{
		&fibretypes.MsgDepositToEscrow{Signer: alice.String(), Amount: sdk.NewInt64Coin(appconsts.BondDenom, 1)},
		banktypes.NewMsgSend(alice, bob, sdk.NewCoins(sdk.NewInt64Coin(appconsts.BondDenom, 1_000_000))),
	}, user.SetGasLimit(1_000_000), user.SetFee(4_000))
	require.NoError(t, err)

	// Both of bob's txs use his first sequence, so each test proposes one.
	blob, err := share.NewV0Blob(share.RandomBlobNamespace(), []byte("unpaid blob"))
	require.NoError(t, err)
	blobTx, _, err := signers(1).CreatePayForBlobs("bob", []*share.Blob{blob}, user.SetGasLimit(1_000_000), user.SetFee(4_000))
	require.NoError(t, err)
	// Promise freshness is checked against the next block's time.
	blockTime := testutil.GenesisTime.Add(time.Duration(testApp.LastBlockHeight()+1) * time.Second)
	pffTx := newSignedPayForFibreTxAt(t, signers(1), "bob", true, blockTime.Add(-time.Second),
		user.SetGasLimit(1_000_000), user.SetFee(4_000))

	return phaseParityFixture{testApp: testApp, blockTime: blockTime, funding: funding, blobTx: blobTx, pffTx: pffTx}
}

// TestProcessProposalRejectsFeesFundedByEarlierMessages checks that
// ProcessProposal runs every ante handler before any fibre message, as
// FinalizeBlock does, so a tx cannot pay fees with coins an earlier tx's
// messages send.
func TestProcessProposalRejectsFeesFundedByEarlierMessages(t *testing.T) {
	t.Run("blob tx", func(t *testing.T) {
		fx := newPhaseParityFixture(t)
		require.Equal(t, abci.ResponseProcessProposal_REJECT, processProposalStatus(t, fx.testApp, fx.funding, fx.blobTx))
	})
	t.Run("pay-for-fibre tx", func(t *testing.T) {
		fx := newPhaseParityFixture(t)
		require.Equal(t, abci.ResponseProcessProposal_REJECT, processProposalStatus(t, fx.testApp, fx.funding, fx.pffTx))
	})
	t.Run("funding tx alone", func(t *testing.T) {
		fx := newPhaseParityFixture(t)
		require.Equal(t, abci.ResponseProcessProposal_ACCEPT, processProposalStatus(t, fx.testApp, fx.funding))
	})
}

// TestPrepareProposalDropsFeesFundedByEarlierMessages checks that
// PrepareProposal does not keep txs whose fees depend on an earlier tx's
// messages.
func TestPrepareProposalDropsFeesFundedByEarlierMessages(t *testing.T) {
	for name, pick := range map[string]func(phaseParityFixture) []byte{
		"blob tx":          func(fx phaseParityFixture) []byte { return fx.blobTx },
		"pay-for-fibre tx": func(fx phaseParityFixture) []byte { return fx.pffTx },
	} {
		t.Run(name, func(t *testing.T) {
			fx := newPhaseParityFixture(t)
			resp, err := fx.testApp.PrepareProposal(&abci.RequestPrepareProposal{
				Txs:    [][]byte{fx.funding, pick(fx)},
				Height: fx.testApp.LastBlockHeight() + 1,
				Time:   fx.blockTime,
			})
			require.NoError(t, err)
			require.Equal(t, [][]byte{fx.funding}, resp.Txs)
		})
	}
}
