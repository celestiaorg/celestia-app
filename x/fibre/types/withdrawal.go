package types

// MaxPendingWithdrawals is the number of pending withdrawals per escrow account
// from which CheckTx and PrepareProposal reject a new MsgRequestWithdrawal. A
// payment that the available balance does not cover reduces pending withdrawals
// one by one, so a short queue keeps settlement cheap. It is a mempool and
// proposal policy only: it does not change block validity.
const MaxPendingWithdrawals = 100
