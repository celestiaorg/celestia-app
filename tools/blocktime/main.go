package main

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"github.com/cometbft/cometbft/rpc/client/http"
)

func main() {
	if err := Run(); err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: %s\n", err)
		os.Exit(1)
	}
}

func Run() error {
	if len(os.Args) < 2 {
		fmt.Printf("Usage: %s <node_rpc> [query_range]\n", os.Args[0])
		return nil
	}

	queryRange := 100
	if len(os.Args) == 3 {
		var err error
		queryRange, err = strconv.Atoi(os.Args[2])
		if err != nil {
			return fmt.Errorf("invalid query_range: %w", err)
		}
	}
	if queryRange < 2 {
		return fmt.Errorf("query_range must be at least 2, got %d", queryRange)
	}

	url := os.Args[1]
	c, err := http.New(url, "/websocket")
	if err != nil {
		return fmt.Errorf("failed to create RPC client: %w", err)
	}
	resp, err := c.Status(context.Background())
	if err != nil {
		return fmt.Errorf("failed to get status: %w", err)
	}
	fmt.Printf("Connected to %s\n", url)
	lastHeight := resp.SyncInfo.LatestBlockHeight
	earliestHeight := max(resp.SyncInfo.EarliestBlockHeight, 1)
	if lastHeight <= earliestHeight {
		return fmt.Errorf("at least two blocks are required to calculate block time (earliest height: %d, latest height: %d)", resp.SyncInfo.EarliestBlockHeight, lastHeight)
	}
	firstHeight := max(lastHeight-int64(queryRange)+1, earliestHeight)
	blockTimes := make([]time.Time, 0, lastHeight-firstHeight+1)
	for height := firstHeight; height <= lastHeight; height++ {
		resp, err := c.Commit(context.Background(), &height)
		if err != nil {
			return fmt.Errorf("failed to get commit at height %d: %w", height, err)
		}

		blockTimes = append(blockTimes, resp.Time)
	}
	avgTime, minTime, maxTime, stdvTime := analyzeBlockTimes(blockTimes)
	fmt.Printf(`
Chain: %s
Block Time (from %d to %d):
	Average: %.2fs
	Min: %.2fs
	Max: %.2fs
	Standard Deviation: %.3fs

`, resp.NodeInfo.Network,
		firstHeight,
		lastHeight,
		avgTime/1000,
		minTime/1000,
		maxTime/1000,
		stdvTime/1000,
	)
	return nil
}

// analyzeBlockTimes returns the average, min, max, and standard deviation of the block times.
// Units are in milliseconds.
func analyzeBlockTimes(times []time.Time) (float64, float64, float64, float64) {
	numberOfObservations := len(times) - 1
	totalTime := times[numberOfObservations].Sub(times[0])
	averageTime := float64(totalTime.Milliseconds()) / float64(numberOfObservations)
	variance, minTime, maxTime := float64(0), float64(0), float64(0)
	for i := range numberOfObservations {
		diff := float64(times[i+1].Sub(times[i]).Milliseconds())
		if minTime == 0 || diff < minTime {
			minTime = diff
		}
		if maxTime == 0 || diff > maxTime {
			maxTime = diff
		}
		variance += (averageTime - diff) * (averageTime - diff)
	}
	stddev := math.Sqrt(variance / float64(numberOfObservations))
	return averageTime, minTime, maxTime, stddev
}
