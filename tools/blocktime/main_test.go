package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRunRejectsInvalidQueryRange(t *testing.T) {
	for _, arg := range []string{"-1", "0", "1", "invalid"} {
		t.Run(arg, func(t *testing.T) {
			// An invalid URL distinguishes argument validation from RPC setup.
			setArgs(t, "://", arg)
			require.ErrorContains(t, Run(), "query_range")
		})
	}
}

func TestRunBlockSamples(t *testing.T) {
	for _, tt := range []struct {
		name     string
		earliest int
		latest   int
		wantErr  bool
	}{
		{"empty chain", 0, 0, true},
		{"one block", 1, 1, true},
		{"one block above height one", 5, 5, true},
		{"two blocks", 1, 2, false},
		{"two retained blocks", 5, 6, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setArgs(t, newBlocktimeRPC(t, tt.earliest, tt.latest))
			err := Run()
			if tt.wantErr {
				require.ErrorContains(t, err, "at least two blocks are required")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestAnalyzeBlockTimes(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		offsets []time.Duration
		want    [4]float64
	}{
		{"two blocks", []time.Duration{0, time.Second}, [4]float64{1000, 1000, 1000, 0}},
		{"three blocks", []time.Duration{0, time.Second, 4 * time.Second}, [4]float64{2000, 1000, 3000, 1000}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			start := time.Unix(0, 0)
			times := make([]time.Time, 0, len(tt.offsets))
			for _, offset := range tt.offsets {
				times = append(times, start.Add(offset))
			}
			avg, minTime, maxTime, stddev := analyzeBlockTimes(times)
			require.Equal(t, tt.want, [4]float64{avg, minTime, maxTime, stddev})
		})
	}
}

func newBlocktimeRPC(t testing.TB, earliest, latest int) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Height int `json:"height,string"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var result string
		switch {
		case request.Method == "status":
			result = fmt.Sprintf(`{"sync_info":{"earliest_block_height":"%d","latest_block_height":"%d"}}`, earliest, latest)
		case request.Method == "commit" && earliest < latest && request.Params.Height >= earliest && request.Params.Height <= latest:
			timestamp := time.Unix(int64(request.Params.Height), 0).UTC().Format(time.RFC3339)
			result = fmt.Sprintf(`{"signed_header":{"header":{"time":%q}}}`, timestamp)
		default:
			t.Errorf("unexpected RPC request %q at height %d", request.Method, request.Params.Height)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, request.ID, result); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func setArgs(t testing.TB, args ...string) {
	t.Helper()

	previous := os.Args
	t.Cleanup(func() { os.Args = previous })
	os.Args = append([]string{"blocktime"}, args...)
}
