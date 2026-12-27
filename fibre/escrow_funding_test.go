package fibre

import (
	"context"
	"testing"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	sdk "github.com/cosmos/cosmos-sdk/types"
	clock "github.com/filecoin-project/go-clock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

type fakeEscrowQuery struct{ fibretypes.QueryClient }

func (fakeEscrowQuery) EscrowAccount(_ context.Context, req *fibretypes.QueryEscrowAccountRequest, _ ...grpc.CallOption) (*fibretypes.QueryEscrowAccountResponse, error) {
	balance := sdk.NewCoin(appconsts.BondDenom, math.NewInt(5))
	return &fibretypes.QueryEscrowAccountResponse{Found: true, EscrowAccount: &fibretypes.EscrowAccount{
		Signer: req.Signer, Balance: balance, AvailableBalance: balance,
	}}, nil
}

type fakeLatestBlock struct {
	cmtservice.ServiceClient
	appVersion uint64
}

func (f *fakeLatestBlock) GetLatestBlock(context.Context, *cmtservice.GetLatestBlockRequest, ...grpc.CallOption) (*cmtservice.GetLatestBlockResponse, error) {
	if f.appVersion == 0 {
		return &cmtservice.GetLatestBlockResponse{}, nil
	}
	return &cmtservice.GetLatestBlockResponse{SdkBlock: &cmtservice.Block{
		Header: cmtservice.Header{Version: cmtversion.Consensus{App: f.appVersion}},
	}}, nil
}

// TestAutoFundRequiresCurrentPricing checks that an auto-funding ledger is not
// seeded on a chain whose app version prices promises differently than this
// client, and that it is seeded once the chain has upgraded.
func TestAutoFundRequiresCurrentPricing(t *testing.T) {
	chain := &fakeLatestBlock{}
	depositor := newMockDepositor()
	ledger := newEscrowLedger("signer1", testEscrowConfig(), clock.New(), txEscrowQuerier{q: fakeEscrowQuery{}, blocks: chain}, depositor, nil)

	require.ErrorContains(t, ledger.ensureSeeded(t.Context()), "no header")
	chain.appVersion = 11
	require.ErrorContains(t, ledger.ensureSeeded(t.Context()), "app version 11")
	require.True(t, ledger.balanceOf().IsZero())

	chain.appVersion = 12
	require.NoError(t, ledger.ensureSeeded(t.Context()))
	require.Equal(t, int64(5), ledger.balanceOf().Int64())
	count, _ := depositor.deposits()
	require.Zero(t, count)
}
