package types

// MaxPendingWithdrawals is the maximum number of pending withdrawals per escrow
// account. A payment that the available balance does not cover reduces pending
// withdrawals one by one, so this bounds the work of one settlement.
const MaxPendingWithdrawals = 100
