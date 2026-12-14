package interop

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"
	"cosmossdk.io/math"
	"github.com/bcp-innovations/hyperlane-cosmos/util"
	warptypes "github.com/bcp-innovations/hyperlane-cosmos/x/warp/types"
	"github.com/celestiaorg/celestia-app/v13/app/params"
	forwardingkeeper "github.com/celestiaorg/celestia-app/v13/x/forwarding/keeper"
	forwardingtypes "github.com/celestiaorg/celestia-app/v13/x/forwarding/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// metadataQuoteHook makes both route gas and custom metadata affect the fee.
// A real Warp/core quote must reach this hook without dropping either input.
type metadataQuoteHook struct{}

func (metadataQuoteHook) Exists(context.Context, util.HexAddress) (bool, error) { return true, nil }
func (metadataQuoteHook) HookType() uint8                                       { return 250 }
func (metadataQuoteHook) PostDispatch(context.Context, util.HexAddress, util.HexAddress, util.StandardHookMetadata, util.HyperlaneMessage, sdk.Coins) (sdk.Coins, error) {
	return nil, fmt.Errorf("test hook only supports quotes")
}

func (metadataQuoteHook) QuoteDispatch(_ context.Context, _, _ util.HexAddress, metadata util.StandardHookMetadata, _ util.HyperlaneMessage) (sdk.Coins, error) {
	return sdk.NewCoins(sdk.NewCoin(params.BondDenom, metadata.GasLimit.AddRaw(int64(len(metadata.CustomHookMetadata))))), nil
}

func (s *ForwardingIntegrationTestSuite) TestQuoteForwardingFeePreservesMetadata() {
	app := s.GetCelestiaApp(s.celestia)
	ism := s.SetupNoopISM(s.celestia)
	mailboxID := s.SetupMailBox(s.celestia, ism, TestCelestiaDomainID)
	tokenID := s.CreateCollateralToken(s.celestia, ism, mailboxID, params.BondDenom)
	ctx := s.celestia.GetContext()

	// Install a metadata-sensitive default hook in real keeper state. The required
	// hook remains the noop created by SetupMailBox.
	router := app.HyperlaneKeeper.PostDispatchRouter()
	router.RegisterModule(250, metadataQuoteHook{})
	hookID, err := router.GetNextSequence(ctx, 250)
	s.Require().NoError(err)
	mailbox, err := app.HyperlaneKeeper.Mailboxes.Get(ctx, mailboxID.GetInternalId())
	s.Require().NoError(err)
	mailbox.DefaultHook = &hookID
	s.Require().NoError(app.HyperlaneKeeper.Mailboxes.Set(ctx, mailboxID.GetInternalId(), mailbox))
	s.Require().NoError(app.WarpKeeper.EnrolledRouters.Set(ctx, collections.Join(tokenID.GetInternalId(), TestChainADomainID), warptypes.RemoteRouter{
		ReceiverDomain:   TestChainADomainID,
		ReceiverContract: util.NewZeroAddress(),
		Gas:              math.NewInt(123),
	}))

	query := forwardingkeeper.NewQueryServerImpl(app.ForwardingKeeper)
	for _, tc := range []struct {
		name, hook, metadata string
		fee                  int64
	}{
		{"default without metadata", "", "", 123},
		{"default with metadata", "", "0x00abcd", 126},
		{"explicit zero with metadata", util.NewZeroAddress().String(), "0x00abcd", 126},
		{"custom with metadata", hookID.String(), "0x00abcd", 126},
	} {
		s.Run(tc.name, func() {
			response, err := query.QuoteForwardingFee(ctx, &forwardingtypes.QueryQuoteForwardingFeeRequest{
				TokenId: tokenID.String(), DestDomain: TestChainADomainID,
				CustomHookId: tc.hook, CustomHookMetadata: tc.metadata,
			})
			s.Require().NoError(err)
			s.Equal(sdk.NewCoin(params.BondDenom, math.NewInt(tc.fee)), response.Fee)
		})
	}
}
