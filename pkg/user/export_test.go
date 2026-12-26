package user

import (
	"slices"
	"time"
)

// WithEvictionPollTimeout lets tests shorten the eviction poll timeout.
func WithEvictionPollTimeout(timeout time.Duration) Option {
	return func(c *TxClient) {
		c.evictionPollTimeout = timeout
	}
}

// AgeTxTrackerForTest makes the tracked transactions with the given hashes, or all of them if none are given,
// older by d.
func (client *TxClient) AgeTxTrackerForTest(d time.Duration, hashes ...string) {
	client.mtx.Lock()
	defer client.mtx.Unlock()
	for hash, info := range client.txTracker {
		if len(hashes) == 0 || slices.Contains(hashes, hash) {
			info.timestamp = info.timestamp.Add(-d)
			client.txTracker[hash] = info
		}
	}
}
