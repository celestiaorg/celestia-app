package fibre

import "sync/atomic"

// unlimitedBudget is the budget that disables the limiter.
const unlimitedBudget int64 = -1

// occupancy tracks marker-accounted and in-flight shard bytes against the
// validator's storage budget.
type occupancy struct {
	used atomic.Int64 // marker-accounted plus in-flight bytes
	// budget is the per-node cap in bytes. Zero admits nothing: the node has no
	// budget yet. A negative value (unlimitedBudget) disables the limiter.
	budget atomic.Int64
}

// newOccupancy returns a counter with the given per-node budget in bytes.
// Pass unlimitedBudget to disable the limit.
func newOccupancy(budget int64) *occupancy {
	occ := &occupancy{}
	occ.budget.Store(budget)
	return occ
}

// setBudget updates the per-node budget.
// Can be recomputed when the validator's stake or the governance parameter changes.
func (o *occupancy) setBudget(newBudget int64) {
	o.budget.Store(newBudget)
}

// usage returns the current marker-accounted and in-flight bytes.
func (o *occupancy) usage() int64 {
	return o.used.Load()
}

// budgetBytes returns the current per-node budget in bytes (< 0 means no limit).
func (o *occupancy) budgetBytes() int64 {
	return o.budget.Load()
}

// seed sets the initial store usage. Should be called at
// startup before the server accepts uploads.
func (o *occupancy) seed(n int64) {
	o.used.Store(n)
}

// release drops n bytes from usage after a store failure or a prune removed them.
func (o *occupancy) release(n int64) {
	o.used.Add(-n)
}

// reserve admits n bytes if they fit under the budget and counts them, returning
// false without reserving when the upload would exceed it. A negative budget
// means no limit.
func (o *occupancy) reserve(n int64) bool {
	budget := o.budget.Load()
	if budget < 0 {
		o.used.Add(n) // no limit set
		return true
	}

	if o.used.Add(n) <= budget {
		return true
	}
	// release added bytes if does not fit in current budget
	o.used.Add(-n)
	return false
}
