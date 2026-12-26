package fibre

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/fibre/validator"
	core "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestDeriveBudget(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64), deriveBudget(math.MaxInt64, 4096, 4096))

	// Stake-weighted split.
	require.Equal(t, int64(25), deriveBudget(100, 1, 4))
	require.Equal(t, int64(50), deriveBudget(100, 2, 4))

	// Non-positive inputs give no capacity instead of dividing by zero.
	require.Zero(t, deriveBudget(0, 10, 100))
	require.Zero(t, deriveBudget(100, 0, 100))
	require.Zero(t, deriveBudget(100, 10, 0))
}

type budgetTestState struct {
	uploadTestState
	head validator.Set
}

func (s *budgetTestState) Head(context.Context) (validator.Set, error) { return s.head, nil }

func (*budgetTestState) FullStakeStorageBudget(context.Context) (int64, error) { return 1 << 40, nil }

// TestUploadsNeedDerivedBudget checks that a server whose validator is not in
// the active set at startup rejects uploads until a recompute derives a budget,
// that it then keeps this budget when the validator leaves the set, and that
// UnlimitedBudget disables the limit.
func TestUploadsNeedDerivedBudget(t *testing.T) {
	server, request := newCoordinatedUploadTest(t)
	server.occ.setBudget(0)
	own := server.state.(*uploadTestState).set
	other, err := core.NewMockPV().GetPubKey()
	require.NoError(t, err)
	withoutUs := validator.Set{ValidatorSet: core.NewValidatorSet([]*core.Validator{core.NewValidator(other, 1)}), Height: 100}
	state := &budgetTestState{uploadTestState: uploadTestState{set: own}, head: withoutUs}
	server.state = state

	require.NoError(t, server.recomputeBudget(t.Context()))
	_, err = server.UploadShard(t.Context(), request(0))
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Zero(t, server.occ.usage())

	state.head = own
	require.NoError(t, server.recomputeBudget(t.Context()))
	_, err = server.UploadShard(t.Context(), request(0))
	require.NoError(t, err)

	state.head = withoutUs
	require.NoError(t, server.recomputeBudget(t.Context()))
	require.Equal(t, int64(1<<40), server.occ.budgetBytes())

	server.Config.UnlimitedBudget = true
	require.NoError(t, server.recomputeBudget(t.Context()))
	require.True(t, server.occ.reserve(1<<41))
}

type refreshObserver struct {
	budgetTestState
	onRefresh func(context.Context)
}

func (s *refreshObserver) FullStakeStorageBudget(ctx context.Context) (int64, error) {
	s.onRefresh(ctx)
	return s.budgetTestState.FullStakeStorageBudget(ctx)
}

// TestBudgetRefreshPrecedesPrune checks that a slow prune pass does not delay
// the refresh of the budget, and that the refresh has a deadline.
func TestBudgetRefreshPrecedesPrune(t *testing.T) {
	server, _ := newCoordinatedUploadTest(t)
	commitment, hash := generateCommitment(), []byte("expired")
	size := writeMarkerTestShard(t, server.store, commitment, hash)
	setPruneEntry(t, server.store, time.Now().Add(-time.Hour), commitment, hash, encodeShardMarkerForBackend(localBackendTag, size))
	server.occ.seed(size)
	own := server.state.(*uploadTestState).set
	usageAtRefresh := int64(-1)
	server.state = &refreshObserver{
		budgetTestState: budgetTestState{uploadTestState: uploadTestState{set: own}, head: own},
		onRefresh: func(ctx context.Context) {
			usageAtRefresh = server.occ.usage()
			_, hasDeadline := ctx.Deadline()
			require.True(t, hasDeadline)
		},
	}

	server.refreshAndPrune(t.Context())
	require.Equal(t, size, usageAtRefresh)
	require.Zero(t, server.occ.usage())
}
