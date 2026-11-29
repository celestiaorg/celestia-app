package docker_e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"
	"celestiaorg/celestia-app/test/docker-e2e/internal"

	"github.com/celestiaorg/celestia-app/v12/pkg/appconsts"
	"github.com/celestiaorg/tastora/framework/docker/cosmos"
	tastoratypes "github.com/celestiaorg/tastora/framework/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	rpctypes "github.com/cometbft/cometbft/rpc/core/types"
	mobyclient "github.com/moby/moby/client"
)

const (
	// knobsBaseAppVersion is the first app version with signalled upgrades.
	knobsBaseAppVersion = 2
	// deferredCatchUpLag is how far behind the wall clock a block must be for
	// deferred persistence "sync" to defer its writes. The node that syncs from
	// genesis starts after the chain is older than this, so the early blocks
	// run deferred and the later ones do not.
	deferredCatchUpLag = 10 * time.Minute
	knobsSyncTimeout   = 30 * time.Minute
	// knobsBaseEraBlocks is how many blocks the chain makes at the base app
	// version, which the multiplexer runs in the v3 child. The genesis sync
	// node is killed inside this era, in [1/2, 5/6) of it.
	knobsBaseEraBlocks = 300
	// knobsTipBlocks is how many blocks past the height at which every node
	// has caught up are compared,
	// so the comparison spans the switch from catching up to the tip.
	knobsTipBlocks = 20
)

// knobsAppTOML returns the [performance] keys of app.toml with every sync
// speedup on or off. blocksync-events-off stays false on every node: it is
// meant to change /block_results and is not part of the default set.
// Older binaries ignore the keys they do not know.
func knobsAppTOML(on bool) map[string]string {
	b := strconv.FormatBool(on)
	mode := `"off"`
	if on {
		mode = `"sync"`
	}
	return map[string]string{
		"parallel-commit":      b,
		"async-pruning":        b,
		"deferred-persistence": mode,
		"execution-caches":     b,
		"signature-preverify":  b,
		"delivertx-batch":      b,
		"blocksync-events-off": "false",
	}
}

// withKnobs returns post-init functions that apply the default node config
// and then turn every sync speedup on or off. appExtra holds extra app.toml
// keys by table ("" is the top level).
func withKnobs(on bool, appExtra map[string]map[string]string) []func(context.Context, *cosmos.ChainNode) error {
	b := strconv.FormatBool(on)
	return append(dockerchain.DefaultPostInit(), func(ctx context.Context, node *cosmos.ChainNode) error {
		if err := editTOML(ctx, node, "config/app.toml", "performance", knobsAppTOML(on)); err != nil {
			return err
		}
		for _, section := range slices.Sorted(maps.Keys(appExtra)) {
			if err := editTOML(ctx, node, "config/app.toml", section, appExtra[section]); err != nil {
				return err
			}
		}
		if err := editTOML(ctx, node, "config/config.toml", "", map[string]string{"parallel_commit_verify": b}); err != nil {
			return err
		}
		return editTOML(ctx, node, "config/config.toml", "blocksync", map[string]string{"pipeline": b})
	})
}

// fastGenesisConfig runs celestia-appd config fast-genesis-sync on the node's
// home, as an operator would before a sync from genesis, and logs its report.
func fastGenesisConfig(t *testing.T) func(context.Context, *cosmos.ChainNode) error {
	return func(ctx context.Context, node *cosmos.ChainNode) error {
		out, errOut, err := node.Exec(ctx, []string{"celestia-appd", "config", "fast-genesis-sync", "--home", node.HomeDir()}, nil)
		t.Logf("%s: config fast-genesis-sync:\n%s%s", node.Name(), out, errOut)
		return err
	}
}

// withSpeedups sets [performance] speedups and [blocksync] speedups.
func withSpeedups(mode string) func(context.Context, *cosmos.ChainNode) error {
	return func(ctx context.Context, node *cosmos.ChainNode) error {
		v := map[string]string{"speedups": strconv.Quote(mode)}
		if err := editTOML(ctx, node, "config/app.toml", "performance", v); err != nil {
			return err
		}
		return editTOML(ctx, node, "config/config.toml", "blocksync", v)
	}
}

// editTOML sets keys of one table in a node's config file without decoding it
// into this module's config structs, which would drop the keys they lack.
func editTOML(ctx context.Context, node *cosmos.ChainNode, path, section string, values map[string]string) error {
	bz, err := node.ReadFile(ctx, path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return node.WriteFile(ctx, path, internal.SetTOMLKeys(bz, section, values))
}

// TestSyncKnobsDeterminism checks that the sync speedups never change what a
// node computes. Validators run with every speedup on, a full node with every
// speedup off, and the chain upgrades through every app version from v2 to
// the latest. A third node then block syncs the whole history from genesis
// with every speedup on, pruning "everything" (so deferred persistence is
// active for blocks older than deferredCatchUpLag) and a SIGKILL inside the
// base era, which the v3 child runs. It is configured with celestia-appd
// config fast-genesis-sync, so its speedups are catch-up only. Two more nodes
// sync from genesis with the same config and speedups "always" and "off". All
// nodes must agree on the block and app hash of every height, through the
// switch from catching up to the tip, and return identical /block_results
// (tx results, gas, events, validator and consensus param updates).
//
// Set CELESTIA_IMAGE and CELESTIA_TAG to a multiplexer image that contains the
// speedups. On an image without them the knob keys are ignored and the test
// checks ordinary multi-version determinism.
func (s *CelestiaTestSuite) TestSyncKnobsDeterminism() {
	t := s.T()
	if testing.Short() {
		t.Skip("skipping sync knobs determinism test in short mode")
	}
	ctx := context.Background()

	tag, err := dockerchain.GetCelestiaTagStrict()
	s.Require().NoError(err)
	cfg := dockerchain.DefaultConfig(s.client, s.network).WithTag(tag)
	cfg.Genesis = cfg.Genesis.WithAppVersion(knobsBaseAppVersion)

	var chain *cosmos.Chain
	err = retryOnPortCollision(ctx, 3, 2*time.Second, func() error {
		built, err := dockerchain.NewCelestiaChainBuilder(t, cfg).
			WithPostInit(withKnobs(true, nil)...).
			Build(ctx)
		if err != nil {
			return err
		}
		if err := built.Start(ctx); err != nil {
			if removeErr := built.Remove(ctx); removeErr != nil {
				t.Logf("Error removing chain after failed start: %v", removeErr)
			}
			return err
		}
		chain = built
		return nil
	})
	s.Require().NoError(err)
	t.Cleanup(func() {
		if err := chain.Remove(ctx); err != nil {
			t.Logf("Error removing chain: %v", err)
		}
	})

	offNode := s.addKnobsNode(ctx, chain, withKnobs(false, nil))
	s.startConsistencyMonitor(ctx, chain.Nodes())

	testBankSend(t, chain, cfg)
	testPFBSubmission(t, chain, cfg)
	s.waitForHeight(ctx, chain.Nodes()[:1], knobsBaseEraBlocks)
	for v := uint64(knobsBaseAppVersion + 1); v <= appconsts.Version; v++ {
		t.Logf("Upgrading to app version %d", v)
		s.UpgradeChain(ctx, chain, cfg, v)
		testBankSend(t, chain, cfg)
		testPFBSubmission(t, chain, cfg)
	}

	validator := chain.Nodes()[0]
	targetHeight, err := validator.Height(ctx)
	s.Require().NoError(err)
	// Every block must be old enough for deferred persistence, so the crash
	// interrupts a deferred sync and every child (and the parent) syncs its
	// era in deferred mode and hands the store over at the upgrade.
	crashFrom, crashTo := int64(knobsBaseEraBlocks/2), int64(knobsBaseEraBlocks*5/6)
	s.waitForDeferredLag(ctx, validator, targetHeight)

	// The command sets pruning "everything", retention and snapshots off and
	// the catch-up-only speedups.
	syncNode := s.addKnobsNode(ctx, chain, append(withKnobs(true, nil), fastGenesisConfig(t)))
	syncClient := s.rpcClient(syncNode)

	// Crash the node in the base era, while the v3 child defers its writes,
	// and restart it on the same data.
	crashHeight := s.waitForHeightWhileCatchingUp(ctx, syncClient, crashFrom, crashTo)
	s.logDeferredLines(ctx, syncNode, "before the crash")
	_, err = s.client.ContainerKill(ctx, syncNode.Name(), mobyclient.ContainerKillOptions{Signal: "SIGKILL"})
	s.Require().NoError(err, "failed to kill sync node")
	t.Logf("Killed the sync node at height %d of %d", crashHeight, targetHeight)
	s.Require().NoError(syncNode.Restart(ctx), "failed to restart sync node after SIGKILL")
	syncClient = s.rpcClient(syncNode)

	// Added only now: starting them earlier gives the sync node time to pass
	// the crash window.
	alwaysNode := s.addKnobsNode(ctx, chain, append(withKnobs(true, nil), fastGenesisConfig(t), withSpeedups("always")))
	offSyncNode := s.addKnobsNode(ctx, chain, append(withKnobs(true, nil), fastGenesisConfig(t), withSpeedups("off")))

	err = s.WaitForSync(ctx, syncClient, knobsSyncTimeout, func(info rpctypes.SyncInfo) bool {
		return !info.CatchingUp && info.LatestBlockHeight >= targetHeight
	})
	s.Require().NoError(err, "sync node did not catch up to height %d", targetHeight)
	s.logDeferredLines(ctx, syncNode, "after the restart")

	// Compare past the switch to the tip on every node: the chain grows while
	// the nodes sync, so the end height is taken once all have caught up.
	nodes := cosmos.ChainNodes{validator, offNode, syncNode, alwaysNode, offSyncNode}
	for _, n := range nodes[3:] {
		err := s.WaitForSync(ctx, s.rpcClient(n), knobsSyncTimeout, func(info rpctypes.SyncInfo) bool {
			return !info.CatchingUp && info.LatestBlockHeight >= targetHeight
		})
		s.Require().NoError(err, "%s did not catch up to height %d", n.Name(), targetHeight)
	}
	tipHeight, err := validator.Height(ctx)
	s.Require().NoError(err)
	endHeight := tipHeight + knobsTipBlocks
	for _, n := range nodes {
		err := s.WaitForSync(ctx, s.rpcClient(n), knobsSyncTimeout, func(info rpctypes.SyncInfo) bool {
			return !info.CatchingUp && info.LatestBlockHeight >= endHeight
		})
		s.Require().NoError(err, "%s did not reach height %d", n.Name(), endHeight)
	}
	for _, n := range nodes[2:] {
		s.logSpeedupLines(ctx, n)
	}
	s.Require().NoError(internal.CheckRange(ctx, rpcNodes(nodes), 1, endHeight))
	s.requireSameBlockResults(ctx, nodes, 1, endHeight)
	t.Logf("Speedups on, off, catch-up only, always and off from genesis agreed on heights 1 to %d (all caught up by %d)", endHeight, tipHeight)
}

// logSpeedupLines logs the node's catch-up switches and db_wal_fsync modes.
func (s *CelestiaTestSuite) logSpeedupLines(ctx context.Context, node *cosmos.ChainNode) {
	var lines []string
	for line := range strings.SplitSeq(s.containerLogs(ctx, node.Name()), "\n") {
		l := strings.ToLower(line)
		if strings.Contains(l, "speedups") || strings.Contains(l, "wal fsync mode") || strings.Contains(l, "switching to consensus") {
			lines = append(lines, line)
		}
	}
	s.T().Logf("%s: %d speedup and WAL fsync mode log lines", node.Name(), len(lines))
	for _, line := range lines[:min(len(lines), 60)] {
		s.T().Log(line)
	}
}

// addKnobsNode adds a full node with the given post-init functions and
// returns it.
func (s *CelestiaTestSuite) addKnobsNode(ctx context.Context, chain *cosmos.Chain, postInit []func(context.Context, *cosmos.ChainNode) error) *cosmos.ChainNode {
	err := chain.AddNode(ctx, cosmos.NewChainNodeConfigBuilder().
		WithNodeType(tastoratypes.NodeTypeConsensusFull).
		WithPostInit(postInit...).
		Build())
	s.Require().NoError(err, "failed to add full node")
	nodes := chain.Nodes()
	return nodes[len(nodes)-1]
}

func (s *CelestiaTestSuite) rpcClient(node *cosmos.ChainNode) rpcclient.Client {
	client, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client of %s", node.Name())
	return client
}

// waitForHeightWhileCatchingUp polls the node until it is catching up at a
// height in [from, to) and returns that height. It fails if the node leaves
// that window first, so a crash there always interrupts the sync.
func (s *CelestiaTestSuite) waitForHeightWhileCatchingUp(ctx context.Context, client rpcclient.Client, from, to int64) int64 {
	deadline := time.Now().Add(knobsSyncTimeout)
	for time.Now().Before(deadline) {
		status, err := client.Status(ctx)
		if err == nil {
			h := status.SyncInfo.LatestBlockHeight
			s.Require().Less(h, to, "sync node passed height %d before it could be crashed mid-sync", to)
			if h >= from {
				s.Require().True(status.SyncInfo.CatchingUp, "sync node stopped catching up at height %d", h)
				return h
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.FailNow("sync node did not reach the crash window", "heights [%d, %d)", from, to)
	return 0
}

// waitForDeferredLag waits until the block at height is more than
// deferredCatchUpLag older than the wall clock, so a node syncing from
// genesis defers its writes up to that height.
func (s *CelestiaTestSuite) waitForDeferredLag(ctx context.Context, node *cosmos.ChainNode, height int64) {
	block, err := s.rpcClient(node).Block(ctx, &height)
	s.Require().NoError(err, "failed to fetch block %d", height)
	wait := time.Until(block.Block.Time.Add(deferredCatchUpLag + time.Minute))
	if wait <= 0 {
		return
	}
	s.T().Logf("Waiting %s until early blocks are old enough for deferred persistence", wait.Round(time.Second))
	select {
	case <-time.After(wait):
	case <-ctx.Done():
		s.Require().NoError(ctx.Err())
	}
}

// logDeferredLines logs the node's deferred persistence log lines. An image
// without the speedups has none, so this only reports.
func (s *CelestiaTestSuite) logDeferredLines(ctx context.Context, node *cosmos.ChainNode, when string) {
	var lines []string
	for line := range strings.SplitSeq(s.containerLogs(ctx, node.Name()), "\n") {
		if strings.Contains(strings.ToLower(line), "deferred") {
			lines = append(lines, line)
		}
	}
	s.T().Logf("%s: %d deferred persistence log lines %s", node.Name(), len(lines), when)
	for _, line := range lines[:min(len(lines), 40)] {
		s.T().Log(line)
	}
}

// requireSameBlockResults fails on the first height where the nodes return
// different /block_results.
func (s *CelestiaTestSuite) requireSameBlockResults(ctx context.Context, nodes cosmos.ChainNodes, from, to int64) {
	clients := make([]rpcclient.Client, len(nodes))
	for i, n := range nodes {
		clients[i] = s.rpcClient(n)
	}
	for h := from; h <= to; h++ {
		var want []byte
		for i, c := range clients {
			res, err := c.BlockResults(ctx, &h)
			s.Require().NoError(err, "block_results of %s at height %d", nodes[i].Name(), h)
			got, err := json.Marshal(res)
			s.Require().NoError(err)
			if i == 0 {
				want = got
				continue
			}
			s.Require().True(bytes.Equal(want, got),
				"block_results differ at height %d\n%s: %s\n%s: %s",
				h, nodes[0].Name(), truncate(want), nodes[i].Name(), truncate(got))
		}
	}
}

func truncate(bz []byte) string {
	const limit = 4000
	if len(bz) > limit {
		return string(bz[:limit]) + "..."
	}
	return string(bz)
}
