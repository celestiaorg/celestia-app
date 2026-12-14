package docker_e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	ctypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/stretchr/testify/require"
)

func TestCortoSlowestIntervals(t *testing.T) {
	base := time.Date(2026, 12, 7, 11, 27, 0, 0, time.UTC)
	// Heights 100..105 with intervals 3s, 9s, 3s, 8s, 2s. Height 103 is
	// missing, so the intervals ending at 103 and 104 are skipped.
	times := map[int64]time.Time{
		100: base,
		101: base.Add(3 * time.Second),
		102: base.Add(12 * time.Second),
		104: base.Add(23 * time.Second),
		105: base.Add(25 * time.Second),
	}

	t.Run("returns the n longest intervals, longest first", func(t *testing.T) {
		got := slowestIntervals(times, 100, 105, 2)
		require.Equal(t, []blockInterval{
			{Height: 102, Duration: 9 * time.Second},
			{Height: 101, Duration: 3 * time.Second},
		}, got)
	})

	t.Run("returns every interval when n exceeds the count", func(t *testing.T) {
		got := slowestIntervals(times, 100, 105, 10)
		require.Equal(t, []blockInterval{
			{Height: 102, Duration: 9 * time.Second},
			{Height: 101, Duration: 3 * time.Second},
			{Height: 105, Duration: 2 * time.Second},
		}, got)
	})

	t.Run("returns nothing for an empty range", func(t *testing.T) {
		require.Empty(t, slowestIntervals(times, 105, 105, 3))
	})
}

func TestCortoP99BlockTime(t *testing.T) {
	base := time.Date(2026, 12, 7, 11, 27, 0, 0, time.UTC)
	times := map[int64]time.Time{}
	// 200 intervals of 3s, then 3 intervals of 9s: p99 is the third-longest.
	for h := int64(0); h <= 200; h++ {
		times[h] = base.Add(time.Duration(h) * 3 * time.Second)
	}
	for i, h := range []int64{201, 202, 203} {
		times[h] = times[200].Add(time.Duration(i+1) * 9 * time.Second)
	}
	require.Equal(t, 9*time.Second, p99BlockTime(times, 0, 203))
}

func TestCortoLogSlowestBlocks(t *testing.T) {
	proposer := cmttypes.Address(make([]byte, 20))
	proposer[19] = 0xAB

	// Fake RPC: height 101 committed in round 1 with one of three precommits
	// missing; any other height returns an error.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Params map[string]string `json:"params"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		if req.Params["height"] != "101" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"height not found"}}`, req.ID)
			return
		}
		result := ctypes.ResultCommit{SignedHeader: cmttypes.SignedHeader{
			Header: &cmttypes.Header{Height: 101, ProposerAddress: proposer},
			Commit: &cmttypes.Commit{Height: 101, Round: 1, Signatures: []cmttypes.CommitSig{
				{BlockIDFlag: cmttypes.BlockIDFlagCommit},
				{BlockIDFlag: cmttypes.BlockIDFlagAbsent},
				{BlockIDFlag: cmttypes.BlockIDFlagCommit},
			}},
		}, CanonicalCommit: true}
		raw, err := cmtjson.Marshal(result)
		require.NoError(t, err)
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, raw)
	}))
	defer server.Close()

	rpcClient, err := newAuthedRPCClient(server.URL, "")
	require.NoError(t, err)

	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	logSlowestBlocks(context.Background(), logf, rpcClient, time.Second, []blockInterval{
		{Height: 102, Duration: 9 * time.Second},
		{Height: 50, Duration: 3 * time.Second},
	})

	require.Len(t, lines, 3)
	require.Equal(t, "  H=102  9s  height 101 committed in round 1, 1/3 precommits missing, proposer "+proposer.String(), lines[1])
	require.True(t, strings.HasPrefix(lines[2], "  H=50  3s  (commit lookup for height 49 failed:"), lines[2])
}

func TestCortoLogSlowestBlocksTimesOut(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // never answer until the test ends
	}))
	defer server.Close()
	defer close(release)

	rpcClient, err := newAuthedRPCClient(server.URL, "")
	require.NoError(t, err)

	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	start := time.Now()
	logSlowestBlocks(context.Background(), logf, rpcClient, 50*time.Millisecond, []blockInterval{
		{Height: 102, Duration: 9 * time.Second},
		{Height: 50, Duration: 3 * time.Second},
	})

	require.Less(t, time.Since(start), 2*time.Second)
	require.Len(t, lines, 3)
	require.Contains(t, lines[1], "commit lookup for height 101 failed")
	require.Contains(t, lines[2], "commit lookup for height 49 failed")
}
