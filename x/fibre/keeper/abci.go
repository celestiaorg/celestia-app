package keeper

import (
	"bytes"
	"time"

	storetypes "cosmossdk.io/store/types"
	"github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// BeginBlocker processes automatic state transitions at the beginning of each block
func (k Keeper) BeginBlocker(ctx sdk.Context) error {
	// Move the freshness floor forward before any promise is validated this block, so a
	// WithdrawalDelay increase can never make an already-pruned promise look fresh again.
	if err := k.updatePromiseFreshnessFloor(ctx); err != nil {
		return err
	}

	// Process available withdrawals first (affects escrow balances)
	if err := k.processAvailableWithdrawals(ctx); err != nil {
		return err
	}

	// Prune processed payments that are outside the retention window
	if err := k.pruneProcessedPayments(ctx); err != nil {
		return err
	}

	return nil
}

// updatePromiseFreshnessFloor nudges the freshness floor forward to the newest
// block_time - WithdrawalDelay, keeping whichever value is higher. Run every block, the
// floor rises steadily with chain time; but when WithdrawalDelay later grows, the new
// (older) candidate loses to the stored floor and nothing moves, so promises that already
// aged out cannot come back. See validatePaymentPromiseStatefulInternal and issue #7606.
func (k Keeper) updatePromiseFreshnessFloor(ctx sdk.Context) error {
	params := k.GetParams(ctx)
	candidate := ctx.BlockTime().Add(-params.WithdrawalDelay)
	current, err := k.GetPromiseFreshnessFloor(ctx)
	if err != nil {
		return err
	}

	// An unset floor is the zero time, so on the very first block the candidate always
	// wins and initializes it.
	if candidate.After(current) {
		k.SetPromiseFreshnessFloor(ctx, candidate)
	}
	return nil
}

// maxWithdrawalPayoutsPerBlock bounds the matured withdrawals BeginBlocker visits per block,
// since withdrawals requested over many blocks can mature together, e.g. after a long gap
// between two block times. It must exceed the withdrawals a block can request (MaxSDKMessages)
// so a backlog drains; the rest stay pending, in order, for the next blocks.
const maxWithdrawalPayoutsPerBlock = 1000

// processAvailableWithdrawals transfers funds from escrow to user accounts
// after a withdrawal becomes available, oldest first and at most
// maxWithdrawalPayoutsPerBlock per block.
func (k Keeper) processAvailableWithdrawals(ctx sdk.Context) error {
	currentTime := ctx.BlockTime()

	// Iterate over withdrawals-by-available index starting from earliest timestamp
	iterator := k.GetWithdrawalsByAvailableIterator(ctx, currentTime)
	defer iterator.Close()

	// Count every visited entry, also one that cannot be paid, so the work is bounded.
	for visited := 0; iterator.Valid() && visited < maxWithdrawalPayoutsPerBlock; iterator.Next() {
		visited++

		// Parse key to extract available_at timestamp and signer address
		availableTime, _, signer, err := k.ParseWithdrawalsByAvailableKey(iterator.Key())
		if err != nil {
			// Log error but continue processing other withdrawals
			k.Logger(ctx).Error("failed to parse withdrawals-by-available key", "error", err)
			continue
		}

		// Stop if we've reached withdrawals not yet available
		if availableTime.After(currentTime) {
			break
		}

		// Get full withdrawal from value
		var withdrawal types.Withdrawal
		k.cdc.MustUnmarshal(iterator.Value(), &withdrawal)
		amount := withdrawal.Amount

		// Convert signer string to AccAddress
		signerAddr, err := sdk.AccAddressFromBech32(signer)
		if err != nil {
			// Log error but continue processing other withdrawals
			k.Logger(ctx).Error("failed to parse signer address", "error", err, "signer", signer)
			continue
		}

		// Load escrow and verify sufficient balance
		escrowAccount, found := k.GetEscrowAccount(ctx, signer)
		if !found {
			// This shouldn't happen, but log and continue
			k.Logger(ctx).Error("escrow account not found during withdrawal processing", "signer", signer)
			continue
		}
		if escrowAccount.Balance.IsLT(amount) {
			// This shouldn't happen, but log and continue
			k.Logger(ctx).Error("escrow account balance is less than withdrawal amount", "signer", signer, "balance", escrowAccount.Balance, "amount", amount)
			continue
		}

		// Transfer before updating escrow state: BeginBlocker continues on bank
		// errors, so persisting Balance first would leave a pending withdrawal
		// with a reduced balance and corrupt further on retry.
		err = k.bankKeeper.SendCoinsFromModuleToAccount(ctx, types.ModuleName, signerAddr, sdk.NewCoins(amount))
		if err != nil {
			// Log error but continue processing other withdrawals
			k.Logger(ctx).Error("failed to process withdrawal", "error", err, "signer", signer)
			continue
		}

		// Decrease total escrow balance
		escrowAccount.Balance = escrowAccount.Balance.Sub(amount)
		k.SetEscrowAccount(ctx, escrowAccount)

		// Remove from both withdrawal indexes
		k.DeleteWithdrawal(ctx, withdrawal)

		// Emit event
		event := types.NewEventWithdrawFromEscrowExecuted(signer, amount)
		if err := ctx.EventManager().EmitTypedEvent(event); err != nil {
			// Log error but continue - event emission failure shouldn't stop processing
			k.Logger(ctx).Error("failed to emit withdrawal executed event", "error", err, "signer", signer)
		}
	}

	return nil
}

// maxProcessedPaymentPrunesPerBlock bounds pruning per block, since records settled over many
// blocks can expire together. It must exceed the settlements a block can hold
// (MaxPayForFibreMessages + MaxSDKMessages) so a backlog drains; keeping a record longer is safe.
const maxProcessedPaymentPrunesPerBlock = 2000

// pruneProcessedPayments removes processed payments outside the retention window,
// measured from creation: a promise is only accepted while creation_timestamp >
// block_time - WithdrawalDelay, after the cutoff, so a pruned record is never needed.
func (k Keeper) pruneProcessedPayments(ctx sdk.Context) error {
	cutoffTime := ctx.BlockTime().Add(-k.GetParams(ctx).PaymentPromiseRetentionWindow())

	store := ctx.KVStore(k.storeKey)
	// Start at the last pruned creation time to skip the LSM tombstones of earlier prunes; the
	// freshness floor keeps every later settlement above it.
	start, end := types.ProcessedPaymentsKeyPrefix, storetypes.PrefixEndBytes(types.ProcessedPaymentsPrefix(cutoffTime))
	if prunedThrough := store.Get(types.ProcessedPaymentsPrunedThroughKey); prunedThrough != nil {
		start = append(bytes.Clone(types.ProcessedPaymentsKeyPrefix), prunedThrough...)
	}
	pruned := 0
	if bytes.Compare(start, end) < 0 {
		iterator := store.Iterator(start, end)
		var last types.ProcessedPayment
		for ; iterator.Valid() && pruned < maxProcessedPaymentPrunesPerBlock; iterator.Next() {
			k.cdc.MustUnmarshal(iterator.Value(), &last)
			store.Delete(iterator.Key())
			k.emitProcessedPaymentPruned(ctx, last)
			pruned++
		}
		iterator.Close()
		if pruned > 0 {
			store.Set(types.ProcessedPaymentsPrunedThroughKey, sdk.FormatTimeBytes(last.CreationTimestamp))
		}
	}

	k.pruneLegacyProcessedPayments(ctx, cutoffTime, maxProcessedPaymentPrunesPerBlock-pruned)
	return nil
}

// pruneLegacyProcessedPayments prunes the pre-v12 indexes by processed time.
func (k Keeper) pruneLegacyProcessedPayments(ctx sdk.Context, cutoffTime time.Time, budget int) {
	if budget <= 0 {
		return
	}
	store := ctx.KVStore(k.storeKey)
	iterator := store.Iterator(types.LegacyProcessedPaymentsByTimeKeyPrefix, storetypes.PrefixEndBytes(types.LegacyProcessedPaymentsByTimePrefix(cutoffTime)))
	defer iterator.Close()

	for ; iterator.Valid() && budget > 0; iterator.Next() {
		budget--
		var processedPayment types.ProcessedPayment
		k.cdc.MustUnmarshal(iterator.Value(), &processedPayment)
		k.deleteLegacyProcessedPayment(ctx, processedPayment)
		k.emitProcessedPaymentPruned(ctx, processedPayment)
	}
}

func (k Keeper) emitProcessedPaymentPruned(ctx sdk.Context, payment types.ProcessedPayment) {
	event := types.NewEventProcessedPaymentPruned(payment.PaymentPromiseHash, payment.ProcessedAt, payment.CreationTimestamp)
	if err := ctx.EventManager().EmitTypedEvent(event); err != nil {
		// Log error but continue - event emission failure shouldn't stop processing
		k.Logger(ctx).Error("failed to emit processed payment pruned event", "error", err, "hash", payment.PaymentPromiseHash)
	}
}
