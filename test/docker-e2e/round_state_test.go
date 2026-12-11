package docker_e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// roundStateJSON returns a consensus_state round_state for height 141 with
// rounds 0..lastRound in its vote set, as celestia-core serves it.
func roundStateJSON(t *testing.T, lastRound int) json.RawMessage {
	t.Helper()
	type roundVotes struct {
		Round              int32    `json:"round"`
		Prevotes           []string `json:"prevotes"`
		PrevotesBitArray   string   `json:"prevotes_bit_array"`
		Precommits         []string `json:"precommits"`
		PrecommitsBitArray string   `json:"precommits_bit_array"`
	}
	votes := make([]roundVotes, 0, lastRound+1)
	for r := range lastRound + 1 {
		votes = append(votes, roundVotes{
			Round:              int32(r),
			Prevotes:           []string{"nil-Vote", fmt.Sprintf("Vote{1:AB 141/%02d/SIGNED_MSG_TYPE_PREVOTE(Prevote) 000000000000 nil}", r), "nil-Vote"},
			PrevotesBitArray:   "BA{3:_x_} 10/30 = 0.33",
			Precommits:         []string{"nil-Vote", "nil-Vote", "nil-Vote"},
			PrecommitsBitArray: "BA{3:___} 0/30 = 0.00",
		})
	}
	votesJSON, err := json.Marshal(votes)
	require.NoError(t, err)
	raw, err := json.Marshal(map[string]any{
		"height/round/step":   fmt.Sprintf("141/%d/4", lastRound),
		"start_time":          "2026-11-13T10:00:00Z",
		"proposal_block_hash": "",
		"locked_block_hash":   "",
		"valid_block_hash":    "",
		"height_vote_set":     json.RawMessage(votesJSON),
		"proposer":            map[string]any{"address": "AB", "index": 1},
	})
	require.NoError(t, err)
	return raw
}

func TestFormatRoundState(t *testing.T) {
	got, err := formatRoundState(roundStateJSON(t, 1))
	require.NoError(t, err)
	require.Contains(t, got, "height/round/step=141/1/4")
	require.Contains(t, got, "round 0 prevotes BA{3:_x_} 10/30 = 0.33")
	require.Contains(t, got, "Vote{1:AB 141/00/SIGNED_MSG_TYPE_PREVOTE(Prevote) 000000000000 nil}")
	require.Contains(t, got, "round 1 precommits BA{3:___} 0/30 = 0.00")
	require.NotContains(t, got, "omitted")
}

// A chain stuck at one height keeps moving to new rounds, so only round 0 and
// the latest rounds are kept.
func TestFormatRoundStateOmitsMiddleRounds(t *testing.T) {
	got, err := formatRoundState(roundStateJSON(t, 20))
	require.NoError(t, err)
	require.Contains(t, got, "round 0 prevotes")
	require.NotContains(t, got, "round 1 prevotes")
	require.NotContains(t, got, "round 17 prevotes")
	for r := 18; r <= 20; r++ {
		require.Contains(t, got, fmt.Sprintf("round %d prevotes", r))
	}
	require.Contains(t, got, "17 rounds omitted")
	require.Less(t, strings.Count(got, "\n"), 20)
}

func TestFormatRoundStateInvalidJSON(t *testing.T) {
	_, err := formatRoundState(json.RawMessage(`not json`))
	require.Error(t, err)
}
