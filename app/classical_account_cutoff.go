package app

import (
	"fmt"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// recordClassicalAccountCutoff records the next account number in the first
// block at appconsts.RejectNewClassicalAccountsVersion. Accounts numbered
// below it existed before the gate, so the ClassicalAccountCreationDecorator
// lets them register a classical key. PreBlocker records it in FinalizeBlock.
// PrepareProposal, ProcessProposal and the check state record the same value
// on their own branch before any tx runs, because they run before PreBlocker
// and their txs can create accounts.
func (app *App) recordClassicalAccountCutoff(ctx sdk.Context) error {
	if ctx.ConsensusParams().Version.GetApp() < appconsts.RejectNewClassicalAccountsVersion {
		return nil
	}
	if _, found := app.MinFeeKeeper.GetClassicalAccountCutoff(ctx); found {
		return nil
	}
	next, err := app.AccountKeeper.AccountNumber.Peek(ctx)
	if err != nil {
		return fmt.Errorf("failed to read the next account number: %w", err)
	}
	app.MinFeeKeeper.SetClassicalAccountCutoff(ctx, next)
	ctx.Logger().Info("recorded classical account cutoff", "account_number", next)
	return nil
}

// PrepareCheckStater runs on the new check state after each commit. It
// records the cutoff there after the commit that sets the gate version, so
// CheckTx sees the same cutoff as the next block's PreBlocker. The check state
// context carries no consensus params, so they are read from the store.
func (app *App) PrepareCheckStater(ctx sdk.Context) {
	ctx = ctx.WithConsensusParams(app.GetConsensusParams(ctx))
	if err := app.recordClassicalAccountCutoff(ctx); err != nil {
		app.Logger().Error("failed to record classical account cutoff on check state", "err", err)
	}
}
