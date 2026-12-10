package docker_e2e

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"

	"github.com/celestiaorg/celestia-app/v13/app"
	icahosttypes "github.com/cosmos/ibc-go/v8/modules/apps/27-interchain-accounts/host/types"
	ibcconnectiontypes "github.com/cosmos/ibc-go/v8/modules/core/03-connection/types"

	"cosmossdk.io/math"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/pkg/user"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	signaltypes "github.com/celestiaorg/celestia-app/v13/x/signal/types"
	tastoradockertypes "github.com/celestiaorg/tastora/framework/docker/cosmos"
	"github.com/celestiaorg/tastora/framework/testutil/wait"
	tastoratypes "github.com/celestiaorg/tastora/framework/types"
	cmtconsensus "github.com/cometbft/cometbft/consensus/types"
	rpcclient "github.com/cometbft/cometbft/rpc/client"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	"github.com/cosmos/cosmos-sdk/crypto/keyring"
	sdk "github.com/cosmos/cosmos-sdk/types"
	slashingtypes "github.com/cosmos/cosmos-sdk/x/slashing/types"
	stakingtypes "github.com/cosmos/cosmos-sdk/x/staking/types"
)

const (
	AppVersionV5  uint64 = 5
	AppVersionV6  uint64 = 6
	AppVersionV7  uint64 = 7
	AppVersionV8  uint64 = 8
	AppVersionV9  uint64 = 9
	AppVersionV10 uint64 = 10

	InflationRateV5 = "0.0536" // 5.36%
	InflationRateV6 = "0.0267" // 2.67%

	UnbondingTimeV5Hours = 504
	UnbondingTimeV6Hours = 337

	MinCommissionRateV5 = "0.05" // 5%
	MinCommissionRateV6 = "0.10" // 10%
	MinCommissionRateV7 = "0.20" // 20%

	MaxCommissionRateV7 = "0.60" // 60%

	EvidenceMaxAgeV5Hours = 504
	EvidenceMaxAgeV6Hours = 337

	EvidenceMaxAgeV5Blocks  = 120960
	EvidenceMaxAgeV6Blocks  = 242640
	EvidenceMaxAgeV8Blocks  = 242640
	EvidenceMaxAgeV9Blocks  = 559940
	EvidenceMaxAgeV10Blocks = 404400
	EvidenceMaxAgeV12Blocks = 1011000

	// IBC MaxExpectedTimePerBlock for v12: 5x the 0.8s block (in nanoseconds)
	MaxExpectedTimePerBlockV12Ns = uint64(4 * time.Second)

	// Block counts the v12 upgrade rescales x3.25 for 0.8s blocks.
	SignedBlocksWindowV12         = int64(32_500)
	HistoricalEntriesV12          = uint32(32_500)
	PaymentPromiseHeightWindowV12 = uint64(3_250)

	// Block params for v9
	MaxBytesV9 = 32 * 1024 * 1024 // 32 MiB
)

// TestAllUpgrades tests all app version upgrades using the signaling mechanism.
// This test runs all upgrade paths.
func (s *CelestiaTestSuite) TestAllUpgrades() {
	if testing.Short() {
		s.T().Skip("skipping celestia-app TestAllUpgrades in short mode")
	}

	tag, err := dockerchain.GetCelestiaTagStrict()
	s.Require().NoError(err)

	// All upgrade paths for comprehensive testing
	tt := []struct {
		baseAppVersion   uint64
		targetAppVersion uint64
	}{
		{
			baseAppVersion:   2,
			targetAppVersion: 3,
		},
		{
			baseAppVersion:   3,
			targetAppVersion: 4,
		},
		{
			baseAppVersion:   4,
			targetAppVersion: 5,
		},
		{
			baseAppVersion:   5,
			targetAppVersion: 6,
		},
		{
			baseAppVersion:   6,
			targetAppVersion: 7,
		},
		{
			baseAppVersion:   7,
			targetAppVersion: 8,
		},
		{
			baseAppVersion:   8,
			targetAppVersion: 9,
		},
		{
			baseAppVersion:   9,
			targetAppVersion: 10,
		},
		{
			baseAppVersion:   10,
			targetAppVersion: 11,
		},
		// The v12.x branch defines the 11 -> 12 upgrade and this image has no
		// v12 binary to embed yet, so jump from v11 straight to v13; the v13
		// handler then runs the v12 upgrade's steps. Replace with 11 -> 12 and
		// 12 -> 13 once a v12 release is embedded.
		{
			baseAppVersion:   11,
			targetAppVersion: 13,
		},
	}

	for _, tc := range tt {
		s.Run(fmt.Sprintf("upgrade from v%d to v%d", tc.baseAppVersion, tc.targetAppVersion), func() {
			s.runUpgradeTest(tag, tc.baseAppVersion, tc.targetAppVersion)
		})
	}
}

// runUpgradeTest starts a chain at the specified baseAppVersion, signals all validators to upgrade,
// waits for the upgrade to occur, then verifies the node is running the targetAppVersion and that
// bank send transactions succeed before and after the upgrade.
func (s *CelestiaTestSuite) runUpgradeTest(ImageTag string, baseAppVersion, targetAppVersion uint64) {
	// Signaling exists from v2 onwards, so target version must be >2.
	s.Require().Greater(targetAppVersion, uint64(2))

	var (
		ctx = context.Background()
		cfg = dockerchain.DefaultConfig(s.client, s.network).WithTag(ImageTag)
		kr  = cfg.Genesis.Keyring()
	)
	cfg.Genesis = cfg.Genesis.WithAppVersion(baseAppVersion)

	// Build and start the chain, retrying on Docker host-port collisions
	// ("address already in use"). When upgrade subtests run sequentially, a
	// prior subtest's containers may not have released their published host
	// ports yet; rebuilding the chain allocates fresh ports. See
	// isPortBindingError for details.
	var chain *tastoradockertypes.Chain
	err := retryOnPortCollision(ctx, 3, 2*time.Second, func() error {
		built, err := dockerchain.NewCelestiaChainBuilder(s.T(), cfg).Build(ctx)
		if err != nil {
			return err
		}
		if err := built.Start(ctx); err != nil {
			// Release the partially-started chain's containers and host ports
			// before retrying so the next attempt can rebind cleanly.
			if removeErr := built.Remove(ctx); removeErr != nil {
				s.T().Logf("Error removing chain after failed start: %v", removeErr)
			}
			return err
		}
		chain = built
		return nil
	})
	s.Require().NoError(err)

	s.T().Cleanup(func() {
		if err := chain.Remove(ctx); err != nil {
			s.T().Logf("Error stopping chain: %v", err)
		}
	})

	s.startConsistencyMonitor(ctx, chain.Nodes())

	// Sanity check: Test bank send before upgrade
	s.T().Log("Testing bank send functionality before upgrade")
	testBankSend(s.T(), chain, cfg)

	s.T().Log("Testing PFB submission functionality before upgrade")
	testPFBSubmission(s.T(), chain, cfg)

	validatorNode := chain.GetNodes()[0]
	rpcClient, err := validatorNode.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	currentAppVer := abciInfo.Response.GetAppVersion()
	s.T().Logf("Current app version before upgrade: %d", currentAppVer)

	records, err := kr.List()
	s.Require().NoError(err, "failed to list accounts")
	s.Require().Len(records, len(chain.GetNodes()), "number of accounts does not match number of nodes")

	// Signal for upgrade and get the upgrade height
	upgradeHeight := s.SignalUpgrade(ctx, chain, validatorNode, cfg, records, targetAppVersion)

	// Record start height - we'll use it later for health assertions
	status, err := rpcClient.Status(ctx)
	s.Require().NoError(err, "failed to get node status")
	startHeight := status.SyncInfo.LatestBlockHeight

	s.T().Logf("Start height: %d, Upgrade height: %d", startHeight, upgradeHeight)

	// Wait until we reach the upgrade height. If the upgrade was already
	// applied (startHeight >= upgradeHeight), just wait for 2 more blocks.
	blocksToWait := max(int(upgradeHeight-startHeight)+2, 2)
	s.T().Logf("Waiting for %d blocks to reach upgrade height plus buffer", blocksToWait)
	s.Require().NoError(wait.ForBlocks(ctx, blocksToWait, chain))

	// Verify the app version has been upgraded
	abciInfo, err = rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")

	// Verify app version is upgraded
	s.Require().Equal(targetAppVersion, abciInfo.Response.GetAppVersion(), "app_version mismatch")

	// Sanity check: Test bank send after upgrade
	s.T().Log("Testing bank send functionality after upgrade")
	testBankSend(s.T(), chain, cfg)

	s.T().Log("Testing PFB submission functionality after upgrade")
	testPFBSubmission(s.T(), chain, cfg)

	s.T().Logf("Checking validator liveness from height %d with minimum %d blocks per validator", startHeight, defaultBlocksPerValidator)
	s.Require().NoError(s.CheckLiveness(ctx, chain), "validator liveness check failed")
}

// TestUpgradeLatest tests the most current version upgrade.
// This test should include any assertions relevant to the current version upgrade.
func (s *CelestiaTestSuite) TestUpgradeLatest() {
	if testing.Short() {
		s.T().Skip("skipping latest upgrade test in short mode")
	}

	tag, err := dockerchain.GetCelestiaTagStrict()
	s.Require().NoError(err)

	cfg := dockerchain.DefaultConfig(s.client, s.network).WithTag(tag)
	cfg.Genesis = cfg.Genesis.WithAppVersion(appconsts.Version - 1)

	ctx := context.Background()
	// Rebuild with fresh host ports if Docker encounters a port collision.
	var chain *tastoradockertypes.Chain
	err = retryOnPortCollision(ctx, 3, 2*time.Second, func() error {
		built, err := dockerchain.NewCelestiaChainBuilder(s.T(), cfg).Build(ctx)
		if err != nil {
			return err
		}
		removed := false
		s.T().Cleanup(func() {
			if !removed {
				if err := built.Remove(ctx); err != nil {
					s.T().Logf("Error removing chain: %v", err)
				}
			}
		})
		if err := built.Start(ctx); err != nil {
			if removeErr := built.Remove(ctx); removeErr != nil {
				s.T().Logf("Error removing chain after failed start: %v", removeErr)
			} else {
				removed = true
			}
			return err
		}
		chain = built
		return nil
	})
	s.Require().NoError(err)
	s.startConsistencyMonitor(ctx, chain.Nodes())

	s.ValidatePreUpgrade(ctx, chain, cfg)
	upgradeHeight := s.UpgradeChain(ctx, chain, cfg, appconsts.Version)
	s.ValidatePostUpgrade(ctx, chain, cfg, upgradeHeight)
}

// UpgradeChain executes the upgrade to the target app version.
func (s *CelestiaTestSuite) UpgradeChain(ctx context.Context, chain tastoratypes.Chain, cfg *dockerchain.Config, appVersion uint64) (upgradeHeight int64) {
	t := s.T()

	validatorNode := chain.GetNodes()[0]
	kr := cfg.Genesis.Keyring()
	records, err := kr.List()
	s.Require().NoError(err, "failed to list keyring records")
	validators := 0
	for _, node := range chain.GetNodes() {
		if node.GetType() == tastoratypes.NodeTypeValidator {
			validators++
		}
	}
	s.Require().Len(records, validators, "number of accounts should match number of validators")

	upgradeHeight = s.SignalUpgrade(ctx, chain, validatorNode, cfg, records, appVersion)

	rpcClient, err := validatorNode.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	currentHeight, err := s.GetLatestBlockHeight(ctx, rpcClient)
	s.Require().NoError(err, "failed to get current height")

	blocksToWait := max(int(upgradeHeight-currentHeight)+2, 2)
	t.Logf("Waiting for %d blocks to reach upgrade height %d", blocksToWait, upgradeHeight)
	s.Require().NoError(wait.ForBlocks(ctx, blocksToWait, chain), "failed to wait for upgrade completion")

	// Verify upgrade completed successfully
	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	s.Require().Equal(appVersion, abciInfo.Response.GetAppVersion(), "should be at app version %v", appVersion)

	t.Logf("Producing 3 more blocks at app version %v", appVersion)
	s.Require().NoError(wait.ForBlocks(ctx, 3, chain), "failed to wait for post-upgrade blocks")

	return upgradeHeight
}

// SignalUpgrade signals for an upgrade to the specified app version and returns the scheduled upgrade height.
func (s *CelestiaTestSuite) SignalUpgrade(
	ctx context.Context,
	chain tastoratypes.Chain,
	validatorNode tastoratypes.ChainNode,
	cfg *dockerchain.Config,
	records []*keyring.Record,
	targetAppVersion uint64,
) int64 {
	// create a TxClient connected to the first validator gRPC endpoint
	cn, ok := validatorNode.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "validator node is not a docker chain node")

	txClient, err := dockerchain.SetupTxClient(ctx, cn, cfg)
	s.Require().NoError(err, "failed to setup TxClient for signaling")

	var (
		gasLimit = uint64(200_000)
		fee      = uint64(200_000)
	)

	// Broadcast every signal before confirming so they land in the same block.
	txHashes := make([]string, len(records))
	for i, rec := range records {
		s.T().Logf("Signaling for upgrade to version %d from validator %d", targetAppVersion, i)

		addr, err := rec.GetAddress()
		s.Require().NoError(err)
		valAddr := sdk.ValAddress(addr).String()
		msg := signaltypes.NewMsgSignalVersion(valAddr, targetAppVersion)

		resp, err := txClient.BroadcastTx(ctx, []sdk.Msg{msg}, user.SetGasLimit(gasLimit), user.SetFee(fee))
		s.Require().NoError(err, "failed to broadcast signal tx")
		txHashes[i] = resp.TxHash
	}
	var lastSignalHeight int64
	for _, txHash := range txHashes {
		resp, err := txClient.ConfirmTx(ctx, txHash)
		s.Require().NoError(err, "failed to confirm signal tx")
		s.Require().Equal(uint32(0), resp.Code, "signal tx failed with code %d", resp.Code)
		lastSignalHeight = max(lastSignalHeight, resp.Height)
	}

	rpcClient, err := validatorNode.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	// CometBFT reports a tx as committed before the app commits its block, so
	// the tally query can still read the state from before the signals.
	err = wait.ForCondition(ctx, 30*time.Second, 250*time.Millisecond, func() (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		info, err := rpcClient.ABCIInfo(callCtx)
		return err == nil && info.Response.LastBlockHeight >= lastSignalHeight, nil
	})
	s.Require().NoError(err, "app did not commit signal height %d", lastSignalHeight)

	s.validateSignalTally(ctx, validatorNode, targetAppVersion)

	beforeUpgrade, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err)
	schedulingVersion := beforeUpgrade.Response.GetAppVersion()

	msgTry := signaltypes.NewMsgTryUpgrade(txClient.DefaultAddress())
	broadcastResp, err := txClient.BroadcastTx(ctx, []sdk.Msg{msgTry}, user.SetGasLimit(gasLimit), user.SetFee(fee))
	s.Require().NoError(err, "failed to broadcast try-upgrade tx")

	// Confirm the tx through CometBFT, not the app's gRPC server. The upgrade
	// lands GetUpgradeHeightDelay blocks after MsgTryUpgrade, and on a fast
	// chain the multiplexer can stop the old binary, and its gRPC server,
	// before the TxClient's next confirmation poll.
	tryUpgradeHeight := s.waitForTxInclusion(ctx, rpcClient, broadcastResp.TxHash)
	s.T().Logf("MsgTryUpgrade included at height %d", tryUpgradeHeight)

	// Wait for one block so that the upgrade transaction is committed
	s.Require().NoError(wait.ForBlocks(ctx, 1, chain))

	// Query upgrade info via gRPC. The upgrade may have already been applied
	// if the upgrade height delay is small (e.g. 3 blocks for chain-id "test").
	// In that case, EndBlocker calls ResetTally which clears the upgrade from
	// the store and the multiplexer switches binaries, breaking the gRPC
	// connection. We handle both cases:
	// 1. Upgrade is still pending: GetUpgrade returns the upgrade height.
	// 2. Upgrade already applied: ABCIInfo shows the target app version.
	client, cleanup, err := getSignalQueryClient(validatorNode)
	s.Require().NoError(err)

	upgradeResp, getUpgradeErr := client.GetUpgrade(ctx, &signaltypes.QueryGetUpgradeRequest{})
	cleanup()

	if getUpgradeErr == nil && upgradeResp != nil && upgradeResp.Upgrade != nil {
		upgradeHeight := upgradeResp.Upgrade.UpgradeHeight
		s.T().Logf("Upgrade pending: app_version=%d height=%d", upgradeResp.Upgrade.AppVersion, upgradeHeight)
		return upgradeHeight
	}

	// GetUpgrade didn't return a pending upgrade. Check if the upgrade has
	// already been applied by querying ABCIInfo via the RPC client.
	s.T().Logf("GetUpgrade returned no pending upgrade (err: %v); checking if the upgrade was already applied", getUpgradeErr)

	// The upgrade height follows from the height MsgTryUpgrade landed at.
	upgradeHeight := tryUpgradeHeight + appconsts.GetUpgradeHeightDelay(cfg.Genesis.ChainID, schedulingVersion)

	// ABCIInfo fails or blocks while the multiplexer swaps binaries at the
	// upgrade height. Bound each call so one blocked request cannot use up the
	// whole poll budget, and allow enough time for a slow binary switch.
	const (
		abciInfoTimeout     = 5 * time.Second
		appSwitchPollBudget = 2 * time.Minute
	)

	// Do not send ABCIInfo until this node has committed a block above the
	// upgrade height. Info reaches the freshly started embedded binary, and
	// older released binaries (celestia-app v4) panic on an Info request that
	// arrives before their stores are loaded. That kills the polled validator,
	// leaves the network with exactly 2/3 of the voting power and halts it.
	// Status is answered by CometBFT without calling the app, so it is safe to
	// poll while the binaries are swapped.
	err = wait.ForCondition(ctx, appSwitchPollBudget, time.Second, func() (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, abciInfoTimeout)
		defer cancel()
		status, err := rpcClient.Status(callCtx)
		if err != nil {
			s.T().Logf("Status failed while waiting for upgrade height %d: %v", upgradeHeight, err)
			return false, nil
		}
		return status.SyncInfo.LatestBlockHeight > upgradeHeight, nil
	})
	if err != nil {
		s.logNodeDiagnostics(ctx, chain.GetNodes())
	}
	s.Require().NoError(err, "node did not commit a block above upgrade height %d", upgradeHeight)

	var currentAppVersion uint64
	err = wait.ForCondition(ctx, appSwitchPollBudget, time.Second, func() (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, abciInfoTimeout)
		defer cancel()
		abciInfo, err := rpcClient.ABCIInfo(callCtx)
		if err != nil {
			s.T().Logf("ABCIInfo failed while waiting for app version %d: %v", targetAppVersion, err)
			return false, nil
		}
		currentAppVersion = abciInfo.Response.GetAppVersion()
		if currentAppVersion != targetAppVersion {
			s.T().Logf("ABCIInfo reports app version %d, waiting for %d", currentAppVersion, targetAppVersion)
		}
		return currentAppVersion == targetAppVersion, nil
	})
	if err != nil {
		s.logNodeDiagnostics(ctx, chain.GetNodes())
	}
	s.Require().NoError(err, "upgrade not pending and app version %d does not match target %d", currentAppVersion, targetAppVersion)

	s.T().Logf("Upgrade already applied: app_version=%d, computed upgrade height=%d", currentAppVersion, upgradeHeight)
	return upgradeHeight
}

// waitForTxInclusion polls CometBFT's tx status until the tx with txHash is
// committed, requires it to have succeeded and returns its height. CometBFT
// answers these queries while the multiplexer swaps app binaries.
func (s *CelestiaTestSuite) waitForTxInclusion(ctx context.Context, rpcClient rpcclient.Client, txHash string) int64 {
	hash, err := hex.DecodeString(txHash)
	s.Require().NoError(err, "failed to decode tx hash %s", txHash)

	var (
		res     *coretypes.ResultTxStatus
		lastErr error
	)
	err = wait.ForCondition(ctx, time.Minute, 250*time.Millisecond, func() (bool, error) {
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		res, lastErr = rpcClient.TxStatus(callCtx, hash)
		if lastErr != nil {
			return false, nil
		}
		switch res.Status {
		case "COMMITTED":
			return true, nil
		case "REJECTED", "EVICTED":
			return false, fmt.Errorf("tx %s is %s: %s", txHash, res.Status, res.Error)
		default:
			return false, nil
		}
	})
	s.Require().NoError(err, "tx %s was not committed: last error: %v", txHash, lastErr)
	s.Require().Equal(uint32(0), res.ExecutionCode, "tx %s failed with code %d: %s", txHash, res.ExecutionCode, res.Error)
	return res.Height
}

// validateSignalTally queries the signal tally for the given app version and verifies
// that the voting power meets or exceeds the threshold power.
func (s *CelestiaTestSuite) validateSignalTally(ctx context.Context, node tastoratypes.ChainNode, appVersion uint64) {
	s.T().Logf("Querying signal tally for app version %d", appVersion)

	client, cleanup, err := getSignalQueryClient(node)
	s.Require().NoError(err)
	defer cleanup()

	resp, err := client.VersionTally(ctx, &signaltypes.QueryVersionTallyRequest{Version: appVersion})
	s.Require().NoError(err, "failed to query tally")

	// Verify that voting power meets or exceeds threshold
	s.Require().True(resp.VotingPower >= resp.ThresholdPower, "voting power (%d) does not meet threshold (%d)", resp.VotingPower, resp.ThresholdPower)
}

func (s *CelestiaTestSuite) ValidatePreUpgrade(ctx context.Context, chain tastoratypes.Chain, cfg *dockerchain.Config) {
	appVersion := appconsts.Version - 1

	node := chain.GetNodes()[0]
	rpcClient, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	s.Require().Equal(appVersion, abciInfo.Response.GetAppVersion(), "should be running v%d", appVersion)
}

func (s *CelestiaTestSuite) ValidatePostUpgrade(ctx context.Context, chain tastoratypes.Chain, cfg *dockerchain.Config, upgradeHeight int64) {
	appVersion := appconsts.Version

	node := chain.GetNodes()[0]
	rpcClient, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	s.Require().Equal(appVersion, abciInfo.Response.GetAppVersion(), "should be running v%d", appVersion)

	// v12 consensus timeouts: 800ms dynamic timeout commit paces blocks.
	s.validateTimeoutInfo(ctx, node, cfg)
	s.validatePacing(ctx, node, upgradeHeight)
	// Block-count parameters rescaled x3.25 by the v12 upgrade handler.
	s.validateEvidenceParams(ctx, node, EvidenceMaxAgeV6Hours, EvidenceMaxAgeV12Blocks, appVersion)
	s.validateBlockCountParams(ctx, node)
	// IBC MaxExpectedTimePerBlock lowered to 4s by the v12 upgrade handler.
	s.validateMaxExpectedTimePerBlock(ctx, node)
	// Block params: max_bytes = 32 MiB
	s.validateBlockParams(ctx, node, MaxBytesV9, appVersion)
}

// validateTimeoutInfo queries ABCIInfo and validates that the consensus timeout
// parameters match the v12 values, or the start-flag overrides the test chain
// runs with.
func (s *CelestiaTestSuite) validateTimeoutInfo(ctx context.Context, node tastoratypes.ChainNode, cfg *dockerchain.Config) {
	rpcClient, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")

	want := appconsts.GetConsensusTimeouts(appconsts.Version)
	if !cfg.DefaultBlockTime {
		want.TimeoutCommit, want.DelayedPrecommitTimeout = dockerchain.TimeoutCommit, dockerchain.DelayedPrecommitTimeout
	}

	ti := abciInfo.Response.TimeoutInfo
	s.Require().Equal(want.TimeoutPropose, ti.TimeoutPropose, "TimeoutPropose mismatch")
	s.Require().Equal(want.TimeoutProposeDelta, ti.TimeoutProposeDelta, "TimeoutProposeDelta mismatch")
	s.Require().Equal(want.TimeoutPrevote, ti.TimeoutPrevote, "TimeoutPrevote mismatch")
	s.Require().Equal(want.TimeoutPrevoteDelta, ti.TimeoutPrevoteDelta, "TimeoutPrevoteDelta mismatch")
	s.Require().Equal(want.TimeoutPrecommit, ti.TimeoutPrecommit, "TimeoutPrecommit mismatch")
	s.Require().Equal(want.TimeoutPrecommitDelta, ti.TimeoutPrecommitDelta, "TimeoutPrecommitDelta mismatch")
	s.Require().Equal(want.TimeoutCommit, ti.TimeoutCommit, "TimeoutCommit mismatch")
	s.Require().Equal(want.DelayedPrecommitTimeout, ti.DelayedPrecommitTimeout, "DelayedPrecommitTimeout mismatch")
	s.Require().Equal(800*time.Millisecond, ti.DynamicTimeoutCommit, "DynamicTimeoutCommit mismatch")
}

// pacingSample is one height's round-0 start and the previous height's commit time.
type pacingSample struct {
	start, prevCommit time.Time
}

// validatePacing polls core's round state for 10 heights from upgradeHeight+3 and
// checks that the dynamic timeout commit spaces height starts.
// ABCIInfo alone can't show what core uses; v12 timeouts apply from H+2.
func (s *CelestiaTestSuite) validatePacing(ctx context.Context, node tastoratypes.ChainNode, upgradeHeight int64) {
	const heights = 10
	rpcClient, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")
	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	timeoutCommit := abciInfo.Response.TimeoutInfo.TimeoutCommit

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	samples := make(map[int64]pacingSample)
	var first int64
	for {
		dump, err := rpcClient.DumpConsensusState(ctx)
		s.Require().NoError(err, "failed to dump consensus state")
		var rs struct {
			Height     int64     `json:"height,string"`
			Step       uint8     `json:"step"`
			StartTime  time.Time `json:"start_time"`
			CommitTime time.Time `json:"commit_time"`
		}
		s.Require().NoError(json.Unmarshal(dump.RoundState, &rs), "failed to decode round state")
		if rs.Height >= upgradeHeight+3 {
			if first == 0 {
				first = rs.Height
			}
			if rs.Height >= first+heights {
				break
			}
			sample := samples[rs.Height]
			sample.start = rs.StartTime
			// From the commit step on, commit_time is this height's commit.
			if rs.Step < uint8(cmtconsensus.RoundStepCommit) && sample.prevCommit.IsZero() {
				sample.prevCommit = rs.CommitTime
			}
			samples[rs.Height] = sample
		}
		select {
		case <-ctx.Done():
			s.Require().NoError(ctx.Err(), "timed out polling round state at height %d", rs.Height)
		case <-time.After(50 * time.Millisecond):
		}
	}
	for _, h := range slices.Sorted(maps.Keys(samples)) {
		sample := samples[h]
		s.T().Logf("pacing height %d: start=%s start-prev_commit=%v", h, sample.start.Format(time.StampMilli), sample.start.Sub(sample.prevCommit))
	}
	s.Require().NoError(checkPacing(samples, timeoutCommit))
}

// checkPacing requires consecutive starts at least 795 ms apart per height, and
// one start after its previous commit by more than timeoutCommit (legacy pacing
// gives exactly timeoutCommit).
func checkPacing(samples map[int64]pacingSample, timeoutCommit time.Duration) error {
	heights := slices.Sorted(maps.Keys(samples))
	floorBinds := false
	for i, h := range heights {
		sample := samples[h]
		if !sample.prevCommit.IsZero() && sample.start.Sub(sample.prevCommit) > timeoutCommit {
			floorBinds = true
		}
		if i == 0 {
			continue
		}
		prev := heights[i-1]
		if gap, want := sample.start.Sub(samples[prev].start), time.Duration(h-prev)*795*time.Millisecond; gap < want {
			return fmt.Errorf("start(%d) - start(%d) = %v, want >= %v", h, prev, gap, want)
		}
	}
	if !floorBinds {
		return fmt.Errorf("no height in %v started more than %v after the previous commit: legacy pacing", heights, timeoutCommit)
	}
	return nil
}

// validateMaxExpectedTimePerBlock queries the IBC connection params and
// validates that the v12 upgrade set MaxExpectedTimePerBlock to 4s.
func (s *CelestiaTestSuite) validateMaxExpectedTimePerBlock(ctx context.Context, node tastoratypes.ChainNode) {
	client, err := getIBCConnectionQueryClient(node)
	s.Require().NoError(err)

	resp, err := client.ConnectionParams(ctx, &ibcconnectiontypes.QueryConnectionParamsRequest{})
	s.Require().NoError(err, "failed to query IBC connection params")

	s.Require().Equal(MaxExpectedTimePerBlockV12Ns, resp.Params.MaxExpectedTimePerBlock,
		"v12 MaxExpectedTimePerBlock mismatch: expected %d ns, got %d ns", MaxExpectedTimePerBlockV12Ns, resp.Params.MaxExpectedTimePerBlock)
}

// validateBlockCountParams validates the slashing, staking and fibre block
// counts the v12 upgrade rescales.
func (s *CelestiaTestSuite) validateBlockCountParams(ctx context.Context, node tastoratypes.ChainNode) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok && dcNode.GrpcConn != nil, "node should be a docker chain node with a gRPC connection")

	slashing, err := slashingtypes.NewQueryClient(dcNode.GrpcConn).Params(ctx, &slashingtypes.QueryParamsRequest{})
	s.Require().NoError(err, "failed to query slashing params")
	s.Require().Equal(SignedBlocksWindowV12, slashing.Params.SignedBlocksWindow, "SignedBlocksWindow mismatch")

	staking, err := stakingtypes.NewQueryClient(dcNode.GrpcConn).Params(ctx, &stakingtypes.QueryParamsRequest{})
	s.Require().NoError(err, "failed to query staking params")
	s.Require().Equal(HistoricalEntriesV12, staking.Params.HistoricalEntries, "HistoricalEntries mismatch")

	fibre, err := fibretypes.NewQueryClient(dcNode.GrpcConn).Params(ctx, &fibretypes.QueryParamsRequest{})
	s.Require().NoError(err, "failed to query fibre params")
	s.Require().Equal(PaymentPromiseHeightWindowV12, fibre.Params.PaymentPromiseHeightWindow, "PaymentPromiseHeightWindow mismatch")
}

// validateBlockParams queries consensus params and validates max_bytes.
func (s *CelestiaTestSuite) validateBlockParams(ctx context.Context, node tastoratypes.ChainNode, expectedMaxBytes int, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "consensus", "params", "--output", "json", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query consensus params via CLI: stderr=%s", string(stderr))

	var consensusParams struct {
		Params struct {
			Block struct {
				MaxBytes string `json:"max_bytes"`
			} `json:"block"`
		} `json:"params"`
	}
	err = json.Unmarshal(stdout, &consensusParams)
	s.Require().NoError(err, "failed to parse consensus params JSON response")

	maxBytesStr := consensusParams.Params.Block.MaxBytes
	s.Require().NotEmpty(maxBytesStr, "max_bytes not found in response")

	actualMaxBytes, err := strconv.Atoi(maxBytesStr)
	s.Require().NoError(err, "failed to parse max_bytes: %s", maxBytesStr)

	s.Require().Equal(expectedMaxBytes, actualMaxBytes, "v%d block max_bytes mismatch: expected %d, got %d", appVersion, expectedMaxBytes, actualMaxBytes)
}

// getSignalQueryClient returns a signaltypes.QueryClient for the provided node.
// If the node is a docker ChainNode with a live *grpc.ClientConn, it is reused.
// Returns an error if no gRPC connection is available.
func getSignalQueryClient(node tastoratypes.ChainNode) (signaltypes.QueryClient, func(), error) {
	if dcNode, ok := node.(*tastoradockertypes.ChainNode); ok && dcNode.GrpcConn != nil {
		return signaltypes.NewQueryClient(dcNode.GrpcConn), func() {}, nil
	}
	return nil, nil, fmt.Errorf("GRPC connection is nil")
}

// getICAHostQueryClient returns an icahosttypes.QueryClient for the provided node.
// If the node is a docker ChainNode with a live *grpc.ClientConn, it is reused.
// Returns an error if no gRPC connection is available.
func getICAHostQueryClient(node tastoratypes.ChainNode) (icahosttypes.QueryClient, error) {
	if dcNode, ok := node.(*tastoradockertypes.ChainNode); ok && dcNode.GrpcConn != nil {
		return icahosttypes.NewQueryClient(dcNode.GrpcConn), nil
	}
	return nil, fmt.Errorf("GRPC connection is nil")
}

// getIBCConnectionQueryClient returns an ibcconnectiontypes.QueryClient for the provided node.
func getIBCConnectionQueryClient(node tastoratypes.ChainNode) (ibcconnectiontypes.QueryClient, error) {
	if dcNode, ok := node.(*tastoradockertypes.ChainNode); ok && dcNode.GrpcConn != nil {
		return ibcconnectiontypes.NewQueryClient(dcNode.GrpcConn), nil
	}
	return nil, fmt.Errorf("GRPC connection is nil")
}

// validateParameters validates that all parameters match expected values for the given app version
// TODO: Refactor or remove entirely. Currently this method deals with app version 5->6, only.
// This method is currently unused.
func (s *CelestiaTestSuite) validateParameters(ctx context.Context, node tastoratypes.ChainNode, appVersion uint64) {
	// Verify we're running the correct app version
	rpcClient, err := node.GetRPCClient()
	s.Require().NoError(err, "failed to get RPC client")

	abciInfo, err := rpcClient.ABCIInfo(ctx)
	s.Require().NoError(err, "failed to fetch ABCI info")
	s.Require().Equal(appVersion, abciInfo.Response.GetAppVersion(), "should be running v%d", appVersion)

	if appVersion == AppVersionV5 {
		s.validateInflationRate(ctx, node, InflationRateV5, AppVersionV5)
		s.validateUnbondingTime(ctx, node, UnbondingTimeV5Hours, AppVersionV5)
		s.validateMinCommissionRate(ctx, node, MinCommissionRateV5, AppVersionV5)
		s.validateEvidenceParams(ctx, node, EvidenceMaxAgeV5Hours, EvidenceMaxAgeV5Blocks, AppVersionV5)
		return
	}

	if appVersion == AppVersionV6 {
		s.validateInflationRate(ctx, node, InflationRateV6, AppVersionV6)
		s.validateUnbondingTime(ctx, node, UnbondingTimeV6Hours, AppVersionV6)
		s.validateMinCommissionRate(ctx, node, MinCommissionRateV6, AppVersionV6)
		s.validateEvidenceParams(ctx, node, EvidenceMaxAgeV6Hours, EvidenceMaxAgeV6Blocks, AppVersionV6)
		// Check ICA host params only on v6: v5 doesn't expose the icahost gRPC query service;
		// the v6 upgrade applies these params per CIP-14.
		s.validateICAHostParams(ctx, node, true, app.IcaAllowMessages(), AppVersionV6)
		return
	}

	if appVersion == AppVersionV7 {
		s.validateMinCommissionRate(ctx, node, MinCommissionRateV7, AppVersionV7)
		s.validateMaxCommissionRate(ctx, node, MaxCommissionRateV7, AppVersionV7)
		return
	}

	if appVersion == AppVersionV8 {
		s.validateEvidenceParams(ctx, node, EvidenceMaxAgeV6Hours, EvidenceMaxAgeV8Blocks, AppVersionV8)
		return
	}

	s.T().Fatalf("invalid app version: %d", appVersion)
}

// validateInflationRate queries and validates the current inflation rate using CLI
func (s *CelestiaTestSuite) validateInflationRate(ctx context.Context, node tastoratypes.ChainNode, expectedRate string, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "mint", "inflation", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query inflation rate via CLI: stderr=%s", string(stderr))

	inflationRateStr := strings.TrimSpace(string(stdout))
	actualDec, err := math.LegacyNewDecFromStr(inflationRateStr)
	s.Require().NoError(err, "failed to parse actual inflation rate")

	expectedDec, err := math.LegacyNewDecFromStr(expectedRate)
	s.Require().NoError(err, "failed to parse expected inflation rate")

	// Use tolerance-based comparison for floating-point precision
	tolerance := math.LegacyNewDecWithPrec(1, 10)
	diff := actualDec.Sub(expectedDec).Abs()
	s.Require().True(diff.LTE(tolerance), "%d inflation rate mismatch: expected %s, got %s, diff=%s", appVersion, expectedRate, inflationRateStr, diff.String())
}

// validateUnbondingTime queries and validates the current unbonding time using CLI
func (s *CelestiaTestSuite) validateUnbondingTime(ctx context.Context, node tastoratypes.ChainNode, expectedHours int, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "staking", "params", "--output", "json", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query staking params via CLI: stderr=%s", string(stderr))

	var stakingParams struct {
		Params struct {
			UnbondingTime string `json:"unbonding_time"`
		} `json:"params"`
	}
	err = json.Unmarshal(stdout, &stakingParams)
	s.Require().NoError(err, "failed to parse staking params JSON response")

	unbondingTimeStr := stakingParams.Params.UnbondingTime
	s.Require().NotEmpty(unbondingTimeStr, "unbonding_time not found in response")

	actualDuration, err := time.ParseDuration(unbondingTimeStr)
	s.Require().NoError(err, "failed to parse unbonding time duration: %s", unbondingTimeStr)

	expectedDuration := time.Duration(expectedHours) * time.Hour
	s.Require().Equal(expectedDuration, actualDuration, "v%d unbonding time mismatch: expected %v (%d hours), got %v", appVersion, expectedDuration, expectedHours, actualDuration)
}

// validateMinCommissionRate queries and validates the current minimum commission rate using CLI
func (s *CelestiaTestSuite) validateMinCommissionRate(ctx context.Context, node tastoratypes.ChainNode, expectedRate string, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "staking", "params", "--output", "json", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query staking params via CLI: stderr=%s", string(stderr))

	var stakingParams struct {
		Params struct {
			MinCommissionRate string `json:"min_commission_rate"`
		} `json:"params"`
	}
	err = json.Unmarshal(stdout, &stakingParams)
	s.Require().NoError(err, "failed to parse staking params JSON response")

	minCommissionRateStr := stakingParams.Params.MinCommissionRate
	s.Require().NotEmpty(minCommissionRateStr, "min_commission_rate not found in response")

	actualDec, err := math.LegacyNewDecFromStr(minCommissionRateStr)
	s.Require().NoError(err, "failed to parse actual min commission rate: %s", minCommissionRateStr)

	expectedDec, err := math.LegacyNewDecFromStr(expectedRate)
	s.Require().NoError(err, "failed to parse expected min commission rate")

	// Use tolerance-based comparison for floating-point precision
	tolerance := math.LegacyNewDecWithPrec(1, 10)
	diff := actualDec.Sub(expectedDec).Abs()
	s.Require().True(diff.LTE(tolerance), "v%d min commission rate mismatch: expected %s, got %s, diff=%s", appVersion, expectedRate, minCommissionRateStr, diff.String())
}

// validateMaxCommissionRate queries all validators and validates that each
// validator's max commission rate is at least the expected value.
func (s *CelestiaTestSuite) validateMaxCommissionRate(ctx context.Context, node tastoratypes.ChainNode, expectedRate string, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "staking", "validators", "--output", "json", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query staking validators via CLI: stderr=%s", string(stderr))

	var validatorsResp struct {
		Validators []struct {
			Commission struct {
				CommissionRates struct {
					MaxRate string `json:"max_rate"`
				} `json:"commission_rates"`
			} `json:"commission"`
		} `json:"validators"`
	}
	err = json.Unmarshal(stdout, &validatorsResp)
	s.Require().NoError(err, "failed to parse staking validators JSON response")
	s.Require().NotEmpty(validatorsResp.Validators, "no validators found in response")

	expectedDec, err := math.LegacyNewDecFromStr(expectedRate)
	s.Require().NoError(err, "failed to parse expected max commission rate")

	for i, val := range validatorsResp.Validators {
		maxRateStr := val.Commission.CommissionRates.MaxRate
		s.Require().NotEmpty(maxRateStr, "max_rate not found for validator %d", i)

		actualDec, err := math.LegacyNewDecFromStr(maxRateStr)
		s.Require().NoError(err, "failed to parse actual max commission rate for validator %d: %s", i, maxRateStr)

		s.Require().True(actualDec.GTE(expectedDec), "v%d validator %d max commission rate too low: expected >= %s, got %s", appVersion, i, expectedRate, maxRateStr)
	}
}

// validateEvidenceParams queries and validates both evidence max age duration and blocks using CLI
func (s *CelestiaTestSuite) validateEvidenceParams(ctx context.Context, node tastoratypes.ChainNode, expectedHours int, expectedBlocks int, appVersion uint64) {
	dcNode, ok := node.(*tastoradockertypes.ChainNode)
	s.Require().True(ok, "node should be a docker chain node")

	networkInfo, err := node.GetNetworkInfo(ctx)
	s.Require().NoError(err, "failed to get network info from chain node")

	rpcEndpoint := fmt.Sprintf("tcp://%s:26657", networkInfo.Internal.Hostname)
	cmd := []string{"celestia-appd", "query", "consensus", "params", "--output", "json", "--node", rpcEndpoint}

	stdout, stderr, err := dcNode.Exec(ctx, cmd, nil)
	s.Require().NoError(err, "failed to query consensus params via CLI: stderr=%s", string(stderr))

	var consensusParams struct {
		Params struct {
			Evidence struct {
				MaxAgeDuration  string `json:"max_age_duration"`
				MaxAgeNumBlocks string `json:"max_age_num_blocks"`
			} `json:"evidence"`
		} `json:"params"`
	}
	err = json.Unmarshal(stdout, &consensusParams)
	s.Require().NoError(err, "failed to parse consensus params JSON response")

	maxAgeDurationStr := consensusParams.Params.Evidence.MaxAgeDuration
	s.Require().NotEmpty(maxAgeDurationStr, "max_age_duration not found in response")

	actualDuration, err := time.ParseDuration(maxAgeDurationStr)
	s.Require().NoError(err, "failed to parse evidence max age duration: %s", maxAgeDurationStr)

	expectedDuration := time.Duration(expectedHours) * time.Hour
	s.Require().Equal(expectedDuration, actualDuration, "v%d evidence max age duration mismatch: expected %v (%d hours), got %v", appVersion, expectedDuration, expectedHours, actualDuration)

	maxAgeNumBlocksStr := consensusParams.Params.Evidence.MaxAgeNumBlocks
	s.Require().NotEmpty(maxAgeNumBlocksStr, "max_age_num_blocks not found in response")

	actualBlocks, err := strconv.Atoi(maxAgeNumBlocksStr)
	s.Require().NoError(err, "failed to parse evidence max age num blocks: %s", maxAgeNumBlocksStr)

	s.Require().Equal(expectedBlocks, actualBlocks, "v%d evidence max age num blocks mismatch: expected %d, got %d", appVersion, expectedBlocks, actualBlocks)
}

// validateICAHostParams queries and validates ICA host params (host_enabled and allow_messages) via gRPC
func (s *CelestiaTestSuite) validateICAHostParams(ctx context.Context, node tastoratypes.ChainNode, expectedHostEnabled bool, expectedAllowMessages []string, appVersion uint64) {
	client, err := getICAHostQueryClient(node)
	s.Require().NoError(err)

	resp, err := client.Params(ctx, &icahosttypes.QueryParamsRequest{})
	s.Require().NoError(err, "failed to query ICA host params")

	s.Require().Equal(expectedHostEnabled, resp.Params.HostEnabled, "v%d icahost host_enabled mismatch: expected %v, got %v", appVersion, expectedHostEnabled, resp.Params.HostEnabled)
	s.Require().Equal(expectedAllowMessages, resp.Params.AllowMessages, "v%d icahost allow_messages mismatch", appVersion)
}
