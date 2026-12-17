package docker_e2e

import (
	"context"
	"math/big"
	"testing"
	"time"

	sdkmath "cosmossdk.io/math"
	hyputil "github.com/bcp-innovations/hyperlane-cosmos/util"
	pdtypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/02_post_dispatch/types"
	coretypes "github.com/bcp-innovations/hyperlane-cosmos/x/core/types"
	warptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"
	"github.com/celestiaorg/tastora/framework/docker/cosmos"
	"github.com/celestiaorg/tastora/framework/testutil/evm"
	sdktx "github.com/cosmos/cosmos-sdk/client/tx"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	ethcommon "github.com/ethereum/go-ethereum/common"
)

// TestHyperlaneRequiredHooks exercises composed required hooks with the Hyperlane
// relayer and validator. It checks:
//   - Bidirectional transfers before installing the hooks.
//   - Required aggregation of Merkle-tree, paid IGP, rate-limit, and pausable hooks.
//   - EVM delivery verified by real 1-of-1 validator signatures.
//   - Unlimited transfers before setting a limit and after removing it.
//   - Rate-limit rejection, time-based refill, and pause/unpause recovery.
//   - Custom noop hooks cannot bypass required controls.
//   - Rejected transfers preserve mailbox, Merkle tree, stored rate limit, IGP fees,
//     token state, and escrow balance without emitting dispatch events.
//   - Return transfers still release collateral after the hooks have run.
func (s *HyperlaneTestSuite) TestHyperlaneRequiredHooks() {
	if testing.Short() {
		s.T().Skip("skipping Hyperlane hook relaying test in short mode")
	}

	ctx := context.Background()
	h := s.setupHyperlaneExportWith(ctx, hypValidatorKey)
	owner := h.chain.GetFaucetWallet().GetFormattedAddress()
	recipient := ethcommon.HexToAddress("0xaF9053bB6c4346381C77C2FeD279B17ABAfCDf4d")

	// Establish both directions before installing the required hook composition.
	s.sendToEVMViaMerkleTree(ctx, h, recipient, 1000)
	s.AssertERC20Balance(ctx, h.reth, h.tokenRouter, recipient, big.NewInt(1000))

	wallet, err := h.chain.CreateWallet(ctx, "hook-return-recipient")
	s.Require().NoError(err)

	returnRecipient, err := bech32ToBytes(wallet.FormattedAddress)
	s.Require().NoError(err)

	s.SendTransferRemoteTxEvm(ctx, h.reth, h.tokenRouter, h.celestiaDomain, returnRecipient, sdkmath.NewInt(500))
	s.AssertBankBalance(ctx, h.chain, wallet.FormattedAddress, h.chain.Config.Denom, sdkmath.NewInt(500))

	rateID := s.createRequiredHook(ctx, h.chain, &pdtypes.MsgCreateRateLimitedHook{
		Owner:     owner,
		MailboxId: h.cfg.MailboxID,
	})
	pauseID := s.createRequiredHook(ctx, h.chain, &pdtypes.MsgCreatePausableHook{
		Owner:     owner,
		MailboxId: h.cfg.MailboxID,
	})
	igpID := s.createCustomIGP(ctx, h.chain, h.rethDomain)

	// Put the failing controls last to exercise rollback of earlier hook writes and fees.
	aggregationID := s.createRequiredHook(ctx, h.chain, &pdtypes.MsgCreateAggregationHook{
		Owner: owner,
		Hooks: []hyputil.HexAddress{h.cfg.MerkleTreeHookID, igpID, rateID, pauseID},
	})
	s.requireHookMessage(ctx, h.chain, &coretypes.MsgSetMailbox{
		Owner:        owner,
		MailboxId:    h.cfg.MailboxID,
		RequiredHook: &aggregationID,
	})

	expected := sdkmath.NewInt(500) // Remaining EVM balance after the return transfer.
	fees := sdk.NewCoins()
	send := func(amount sdkmath.Int, customHook *hyputil.HexAddress, checkpoint uint32) {
		s.T().Helper()
		msg := newHookTransfer(h, recipient, amount, customHook)
		s.requireHookMessage(ctx, h.chain, msg)
		expected = expected.Add(amount)
		s.AssertERC20Balance(ctx, h.reth, h.tokenRouter, recipient, expected.BigInt())
		s.waitForCheckpoint(ctx, h.deployer, checkpoint)
		fees = fees.Add(msg.MaxFee) // The transfer pays the exact IGP quote.
		s.Require().Equal(fees, s.queryIgpClaimable(ctx, h.chain, igpID))
	}

	capacity := pdtypes.RateLimitDuration // One raw token unit refills per second.
	send(capacity.AddRaw(1), nil, 1)

	s.requireHookMessage(ctx, h.chain, &pdtypes.MsgSetRateLimit{
		Owner:       owner,
		HookId:      rateID,
		TokenId:     h.cfg.TokenID,
		MaxCapacity: capacity,
	})
	send(capacity, nil, 2)
	s.Require().True(s.queryTokenRateLimit(ctx, h, rateID).TokenRateLimit.FilledLevel.IsZero(),
		"transfer did not consume the full bucket")

	// The entire daily capacity cannot refill during this test, even if delivery takes time.
	s.assertHookTransferRejected(ctx, h, rateID, igpID,
		newHookTransfer(h, recipient, capacity, nil), "rate limit exceeded")
	s.assertHookTransferRejected(ctx, h, rateID, igpID,
		newHookTransfer(h, recipient, capacity, &h.cfg.HooksID), "rate limit exceeded")

	s.waitForHookRefill(ctx, h, rateID)

	s.requireHookMessage(ctx, h.chain, &pdtypes.MsgSetPausableHookPaused{
		Owner:  owner,
		HookId: pauseID,
		Paused: true,
	})

	s.assertHookTransferRejected(ctx, h, rateID, igpID,
		newHookTransfer(h, recipient, sdkmath.NewInt(1), nil), "pausable hook paused")
	s.assertHookTransferRejected(ctx, h, rateID, igpID,
		newHookTransfer(h, recipient, sdkmath.NewInt(1), &h.cfg.HooksID), "pausable hook paused")

	s.requireHookMessage(ctx, h.chain, &pdtypes.MsgSetPausableHookPaused{
		Owner:  owner,
		HookId: pauseID,
		Paused: false,
	})
	send(sdkmath.NewInt(1), &h.cfg.HooksID, 3)

	s.requireHookMessage(ctx, h.chain, &pdtypes.MsgRemoveRateLimit{
		Owner:   owner,
		HookId:  rateID,
		TokenId: h.cfg.TokenID,
	})
	send(capacity.AddRaw(1), nil, 4)

	// A return transfer still releases collateral after the composed hooks have run.
	s.SendTransferRemoteTxEvm(ctx, h.reth, h.tokenRouter, h.celestiaDomain, returnRecipient, sdkmath.NewInt(1))
	s.AssertBankBalance(ctx, h.chain, wallet.FormattedAddress, h.chain.Config.Denom, sdkmath.NewInt(501))
}

func (s *HyperlaneTestSuite) broadcastHookMessage(ctx context.Context, chain *cosmos.Chain, msg sdk.Msg) sdk.TxResponse {
	s.T().Helper()

	broadcaster := cosmos.NewBroadcaster(chain)
	// Submit failures on-chain, so assertions exercise DeliverTx rollback rather than simulation.
	broadcaster.ConfigureFactoryOptions(func(f sdktx.Factory) sdktx.Factory {
		return f.WithGas(1_000_000).WithSimulateAndExecute(false)
	})

	resp, err := broadcaster.BroadcastMessages(ctx, chain.GetFaucetWallet(), msg)
	s.Require().NoError(err)
	return resp
}

func (s *HyperlaneTestSuite) requireHookMessage(ctx context.Context, chain *cosmos.Chain, msg sdk.Msg) sdk.TxResponse {
	s.T().Helper()

	resp := s.broadcastHookMessage(ctx, chain, msg)
	s.Require().Equalf(uint32(0), resp.Code, "transaction failed: %s", resp.RawLog)
	return resp
}

func (s *HyperlaneTestSuite) createRequiredHook(ctx context.Context, chain *cosmos.Chain, msg sdk.Msg) hyputil.HexAddress {
	s.T().Helper()

	resp := s.requireHookMessage(ctx, chain, msg)
	for _, event := range resp.Events {
		switch event.Type {
		case "hyperlane.core.post_dispatch.v1.EventCreateRateLimitedHook",
			"hyperlane.core.post_dispatch.v1.EventCreatePausableHook",
			"hyperlane.core.post_dispatch.v1.EventCreateAggregationHook":
			typed, err := sdk.ParseTypedEvent(event)
			s.Require().NoError(err)

			switch e := typed.(type) {
			case *pdtypes.EventCreateRateLimitedHook:
				return e.RateLimitedHookId
			case *pdtypes.EventCreatePausableHook:
				return e.PausableHookId
			case *pdtypes.EventCreateAggregationHook:
				return e.AggregationHookId
			}
		}
	}

	s.T().Fatal("hook creation event missing")
	return hyputil.HexAddress{}
}

func newHookTransfer(h *hyperlaneExportSetup, recipient ethcommon.Address, amount sdkmath.Int, customHook *hyputil.HexAddress) *warptypes.MsgRemoteTransfer {
	return &warptypes.MsgRemoteTransfer{
		Sender:            h.chain.GetFaucetWallet().GetFormattedAddress(),
		TokenId:           h.cfg.TokenID,
		DestinationDomain: h.rethDomain,
		Recipient:         evm.PadAddress(recipient),
		Amount:            amount,
		CustomHookId:      customHook,
		GasLimit:          sdkmath.NewInt(1),
		MaxFee:            sdk.NewInt64Coin(h.chain.Config.Denom, 200001),
	}
}

func (s *HyperlaneTestSuite) queryTokenRateLimit(ctx context.Context, h *hyperlaneExportSetup, rateID hyputil.HexAddress) pdtypes.EffectiveTokenRateLimit {
	s.T().Helper()

	pd := pdtypes.NewQueryClient(h.chain.GetNode().GrpcConn)
	res, err := pd.TokenRateLimit(ctx, &pdtypes.QueryTokenRateLimitRequest{
		HookId:  rateID.String(),
		TokenId: h.cfg.TokenID.String(),
	})
	s.Require().NoError(err)
	return res.EffectiveTokenRateLimit
}

func (s *HyperlaneTestSuite) waitForHookRefill(ctx context.Context, h *hyperlaneExportSetup, rateID hyputil.HexAddress) {
	s.T().Helper()

	pd := pdtypes.NewQueryClient(h.chain.GetNode().GrpcConn)
	request := &pdtypes.QueryTokenRateLimitRequest{
		HookId:  rateID.String(),
		TokenId: h.cfg.TokenID.String(),
	}

	s.Require().Eventually(func() bool {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()

		res, err := pd.TokenRateLimit(ctx, request)
		return err == nil && res.EffectiveTokenRateLimit.CurrentLevel.GTE(sdkmath.NewInt(1))
	}, time.Minute, time.Second, "bucket did not refill")
}

type hookState struct {
	mailbox    coretypes.Mailbox
	merkle     *pdtypes.QueryMerkleTreeHookResponse
	token      *warptypes.QueryTokenResponse
	limit      pdtypes.TokenRateLimit
	fees       sdk.Coins
	collateral sdkmath.Int
}

func (s *HyperlaneTestSuite) queryHookState(ctx context.Context, h *hyperlaneExportSetup, rateID, igpID hyputil.HexAddress) hookState {
	s.T().Helper()

	conn := h.chain.GetNode().GrpcConn
	core := coretypes.NewQueryClient(conn)
	pd := pdtypes.NewQueryClient(conn)
	warp := warptypes.NewQueryClient(conn)

	mailbox, err := core.Mailbox(ctx, &coretypes.QueryMailboxRequest{Id: h.cfg.MailboxID.String()})
	s.Require().NoError(err)

	merkle, err := pd.MerkleTreeHook(ctx, &pdtypes.QueryMerkleTreeHookRequest{Id: h.cfg.MerkleTreeHookID.String()})
	s.Require().NoError(err)

	token, err := warp.Token(ctx, &warptypes.QueryTokenRequest{Id: h.cfg.TokenID.String()})
	s.Require().NoError(err)

	return hookState{
		mailbox: mailbox.Mailbox,
		merkle:  merkle,
		token:   token,
		// CurrentLevel changes with block time; persisted bucket state must not change on failure.
		limit: s.queryTokenRateLimit(ctx, h, rateID).TokenRateLimit,
		fees:  s.queryIgpClaimable(ctx, h.chain, igpID),
		collateral: *s.QueryBankBalance(ctx, h.chain,
			authtypes.NewModuleAddress(warptypes.ModuleName).String(), h.chain.Config.Denom),
	}
}

func (s *HyperlaneTestSuite) assertHookTransferRejected(ctx context.Context, h *hyperlaneExportSetup, rateID, igpID hyputil.HexAddress, msg *warptypes.MsgRemoteTransfer, reason string) {
	s.T().Helper()

	before := s.queryHookState(ctx, h, rateID, igpID)
	resp := s.broadcastHookMessage(ctx, h.chain, msg)

	s.Require().NotZero(resp.Code, "expected hook rejection")
	s.Require().Contains(resp.RawLog, reason)
	s.Require().Equal(before, s.queryHookState(ctx, h, rateID, igpID),
		"failed dispatch changed hook, mailbox, or collateral state")

	for _, event := range resp.Events {
		s.Require().NotEqual("hyperlane.core.v1.EventDispatch", event.Type, "failed dispatch leaked an event")
	}
}
