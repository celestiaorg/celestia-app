package app

import (
	"fmt"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// recordClassicalAccountCutoff records the next account number in the first
// block at appconsts.RejectNewClassicalAccountsVersion. Accounts numbered
// below it existed before the gate, so the ClassicalAccountCreationDecorator
// lets them register a classical key.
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
