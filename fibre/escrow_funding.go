package fibre

import (
	"context"
	"errors"
	"fmt"
	stdmath "math"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v12/pkg/user"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"github.com/cosmos/cosmos-sdk/client/grpc/cmtservice"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc"
)

// minAutoFundAppVersion is the first app version that charges an escrow the
// amount [fibretypes.PaymentAmount] returns. Earlier versions charge more per
// promise, so a ledger that uses this amount would sign more than the escrow
// covers.
const minAutoFundAppVersion = 12

// txDepositor implements [Depositor] by broadcasting MsgDepositToEscrow through
// the tx client that owns the escrow account, then confirming inclusion.
type txDepositor struct{ tx *user.TxClient }

func (d txDepositor) DepositToEscrow(ctx context.Context, signer string, amount math.Int) error {
	msg := &fibretypes.MsgDepositToEscrow{
		Signer: signer,
		Amount: sdk.NewCoin(appconsts.BondDenom, amount),
	}
	if _, err := d.tx.SubmitTx(ctx, []sdk.Msg{msg}); err != nil {
		return err
	}
	return nil
}

// txEscrowQuerier implements [EscrowQuerier] via the x/fibre Query/EscrowAccount
// RPC over the tx client's gRPC connection. It returns an error if the app version
// of the chain is below [minAutoFundAppVersion].
type txEscrowQuerier struct {
	q      fibretypes.QueryClient
	blocks cmtservice.ServiceClient
}

func newTxEscrowQuerier(tx *user.TxClient) txEscrowQuerier {
	return txEscrowQuerier{q: fibretypes.NewQueryClient(tx.GRPCConn()), blocks: cmtservice.NewServiceClient(tx.GRPCConn())}
}

func (e txEscrowQuerier) EscrowBalance(ctx context.Context, signer string) (math.Int, error) {
	if err := e.checkAppVersion(ctx); err != nil {
		return math.ZeroInt(), err
	}
	resp, err := e.q.EscrowAccount(ctx, &fibretypes.QueryEscrowAccountRequest{Signer: signer})
	if err != nil {
		return math.ZeroInt(), err
	}
	// The query reports a missing account via Found=false (not an error), with a
	// zero-value EscrowAccount whose Balance.Amount is nil.
	if !resp.Found || resp.EscrowAccount == nil {
		return math.ZeroInt(), nil
	}
	// Seed from AvailableBalance, not Balance: the former already excludes funds
	// locked by pending withdrawals, so the local ledger never admits against
	// money that is on its way out of the escrow.
	if bal := resp.EscrowAccount.AvailableBalance.Amount; !bal.IsNil() {
		return bal, nil
	}
	return math.ZeroInt(), nil
}

// checkAppVersion runs once per ledger, before the first promise or deposit.
func (e txEscrowQuerier) checkAppVersion(ctx context.Context) error {
	resp, err := e.blocks.GetLatestBlock(ctx, &cmtservice.GetLatestBlockRequest{}, grpc.MaxCallRecvMsgSize(stdmath.MaxInt32))
	if err != nil {
		return fmt.Errorf("getting the app version from the latest block: %w", err)
	}
	if resp.SdkBlock == nil {
		return errors.New("getting the app version: the latest block has no header")
	}
	if version := resp.SdkBlock.Header.Version.App; version < minAutoFundAppVersion {
		return fmt.Errorf("escrow auto-funding needs app version %d or later, the chain runs app version %d", minAutoFundAppVersion, version)
	}
	return nil
}
