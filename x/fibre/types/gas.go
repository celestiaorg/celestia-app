package types

import (
	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v11/pkg/appconsts"
	sdk "github.com/cosmos/cosmos-sdk/types"
)

// EstimateGasForPayForFibre estimates the gas required for a PayForFibre message.
// The formula is: GasFibre = B + A × n
// where:
//
//	B = 650,000 — fixed cost per blob
//	A = 45,000 — per-chunk cost
//	n = ⌈blobSize / 262,144⌉ — number of 256 KiB chunks
//
// This formula is standalone and not dependent on GasPerBlobByte or GasPerCelestiaByte.
// It is the single source of truth for both the on-chain settlement charge (x/fibre
// keeper) and the client-side escrow accounting, so the two never disagree.
func EstimateGasForPayForFibre(blobSize uint32) uint64 {
	if blobSize == 0 {
		return appconsts.PFBFibreGasFixedCost
	}
	chunks := (uint64(blobSize) + uint64(appconsts.PFBFibreChunkSize) - 1) / uint64(appconsts.PFBFibreChunkSize)
	return appconsts.PFBFibreGasFixedCost + appconsts.PFBFibreGasPerChunk*chunks
}

// CheckTxSettlementGasReserve is the gas that a pay-for-fibre tx must have left
// after CheckTx settles it on a discarded branch. It covers the circuit breaker
// lookup of the message router (1,000 gas) and the bank balances that other txs
// and the begin blockers change before FinalizeBlock runs the tx: up to 33 gas
// more per digit for each of the four balances that the ante handler and the
// settlement read and write, plus the write of a fee collector balance that was
// zero.
const CheckTxSettlementGasReserve uint64 = 7_500

// CheckTxSettlementGasBudget is the most gas that CheckTx and recheck spend to
// settle a promise on a discarded branch. A settlement without pending
// withdrawals uses less than half of it. Each pending withdrawal that a
// settlement reduces adds gas, so CheckTx rejects a pay-for-fibre tx for an
// escrow whose settlement must reduce many of them.
const CheckTxSettlementGasBudget uint64 = 100_000

// EstimateGasForPayForFibreSignatureVerification returns fixed plus per signature ante gas.
func EstimateGasForPayForFibreSignatureVerification(validatorSignatureCount uint64) uint64 {
	return appconsts.PFFibreTxGasFixedCost +
		validatorSignatureCount*appconsts.PFFibreGasPerValidatorSignature
}

// PaymentAmount returns the escrow payment charged for settling a Fibre blob of the
// given size. It mirrors the keeper's calculatePaymentAmount: 1 utia per gas in
// appconsts.BondDenom. Clients use this to size escrow reservations and deposits
// without round-tripping to the chain.
func PaymentAmount(blobSize uint32) sdk.Coin {
	return sdk.NewCoin(appconsts.BondDenom, math.NewIntFromUint64(EstimateGasForPayForFibre(blobSize)))
}
