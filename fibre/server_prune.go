package fibre

import (
	"context"
	"errors"
	"time"
)

const (
	pruneInterval = time.Minute
	// budgetRefreshTimeout bounds how long a refresh can delay a prune pass.
	budgetRefreshTimeout = 10 * time.Second
)

// startPruneLoop starts a background goroutine that periodically prunes expired entries from the store.
// It runs every minute and removes entries with pruneAt times before the current time.
// The loop stops when the context is cancelled.
func (s *Server) startPruneLoop(ctx context.Context) {
	ticker := time.NewTicker(pruneInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.refreshAndPrune(ctx)
		}
	}
}

// refreshAndPrune runs one tick of the prune loop. It refreshes the budget
// first, because a prune pass can be slow and a budget of 0 rejects all uploads.
func (s *Server) refreshAndPrune(ctx context.Context) {
	refreshCtx, cancel := context.WithTimeout(ctx, budgetRefreshTimeout)
	defer cancel()
	if err := s.recomputeBudget(refreshCtx); err != nil {
		s.log.WarnContext(ctx, "budget recompute failed; keeping previous budget", "error", err)
	}
	s.prune(ctx)
}

func (s *Server) prune(ctx context.Context) {
	start := time.Now()
	var (
		totalPruned  int
		integrityErr error
		deleteErr    error
		cursor       []byte
	)

	for {
		pruned, freed, next, err := s.store.pruneBefore(ctx, start, cursor)
		totalPruned += pruned
		if freed > 0 {
			s.occ.release(freed)
		}
		if err != nil {
			// Check the type directly so a joined database failure is not treated as a partial deletion failure.
			if partial, ok := err.(*partialDeleteError); ok {
				if deleteErr == nil {
					deleteErr = partial.err
				}
				err = partial.integrityErr
			} else if !errors.Is(err, ErrStoreIntegrity) || ctx.Err() != nil {
				s.metrics.observePrune(ctx, start, totalPruned, err)
				s.log.ErrorContext(ctx, "failed to prune store", "error", err, "elapsed (ms)", time.Since(start).Milliseconds())
				return
			}
			if errors.Is(err, ErrStoreIntegrity) && integrityErr == nil {
				integrityErr = err
			}
		}

		if len(next) == 0 || ctx.Err() != nil {
			break
		}
		cursor = next
	}

	if integrityErr != nil {
		s.log.WarnContext(ctx, "prune skipped corrupt shard markers", "error", integrityErr,
			"elapsed (ms)", time.Since(start).Milliseconds())
	}
	if deleteErr != nil {
		s.log.WarnContext(ctx, "prune retained failed payload deletions", "error", deleteErr,
			"elapsed (ms)", time.Since(start).Milliseconds())
	}
	s.metrics.observePrune(ctx, start, totalPruned, deleteErr)

	if totalPruned > 0 {
		s.log.InfoContext(ctx, "pruned expired entries", "pruned", totalPruned, "elapsed (ms)", time.Since(start).Milliseconds())
	}
}
