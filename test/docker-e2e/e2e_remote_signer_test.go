package docker_e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tastoracontainertypes "github.com/celestiaorg/tastora/framework/docker/container"
	"github.com/celestiaorg/tastora/framework/testutil/config"
	"github.com/celestiaorg/tastora/framework/testutil/wait"
	cometcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/privval"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"
)

const (
	// kmsImageEnvVar and kmsTagEnvVar override the celestiaorg/kms image
	// under test. celestiaorg/kms is cosmos/kms plus SignRawBytes, which a
	// Celestia proposer needs to sign its compact block.
	kmsImageEnvVar  = "CELESTIA_KMS_IMAGE"
	kmsTagEnvVar    = "CELESTIA_KMS_TAG"
	defaultKMSImage = "ghcr.io/celestiaorg/kms"
	defaultKMSTag   = "v0.1.1-celestia"
	// remoteSignerPort is the validator's priv_validator_laddr port.
	remoteSignerPort = 26659
	// kmsProposals is how many blocks the kms-backed validator must propose.
	kmsProposals = 3
)

// TestRemoteSignerKMS moves one validator's consensus key to celestiaorg/kms.
// The validator restarts with priv_validator_laddr set and a throwaway key
// file, so every vote, proposal and compact-block signature it makes comes
// from kms. The test checks that the validator proposes blocks again, that
// kms signed compact blocks through SignRawBytes, and that the chain stays
// live.
func (s *CelestiaTestSuite) TestRemoteSignerKMS() {
	t := s.T()
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	ctx := context.Background()

	cfg := dockerchain.DefaultConfig(s.client, s.network)
	celestia, err := dockerchain.NewCelestiaChainBuilder(t, cfg).Build(ctx)
	s.Require().NoError(err, "failed to build chain")
	s.Require().NoError(celestia.Start(ctx), "failed to start chain")
	t.Cleanup(func() {
		if err := celestia.Remove(ctx); err != nil {
			t.Logf("Error removing chain: %v", err)
		}
	})

	nodes := celestia.Nodes()
	kmsIdx := len(nodes) - 1
	node := nodes[kmsIdx]
	val, ok := cfg.Genesis.Validator(kmsIdx)
	s.Require().True(ok)
	valKey := val.PrivateKey()

	s.Require().NoError(wait.ForBlocks(ctx, 3, celestia), "chain did not start")

	// kms gets the validator key and dials the node. It retries until the
	// node listens for it.
	kmsHome := t.TempDir()
	s.Require().NoError(os.Chmod(kmsHome, 0o755))
	keyJSON, err := cmtjson.MarshalIndent(valKey, "", "  ")
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(filepath.Join(kmsHome, "priv_validator_key.json"), keyJSON, 0o600))
	kmsConfig := fmt.Sprintf(`chains:
  - id: %[1]s
validators:
  - chain_id: %[1]s
    addr: tcp://%[2]s:%[3]d
    identity_key: identity.json
keys:
  - chain_ids: [%[1]s]
    backend: file
    algorithm: ed25519
    key_file: priv_validator_key.json
`, cfg.Genesis.ChainID, node.HostName(), remoteSignerPort)
	s.Require().NoError(os.WriteFile(filepath.Join(kmsHome, "kms.yaml"), []byte(kmsConfig), 0o644))

	networkName, err := getNetworkNameFromID(ctx, s.client, s.network)
	s.Require().NoError(err)
	kmsImage, kmsTag := envOr(kmsImageEnvVar, defaultKMSImage), envOr(kmsTagEnvVar, defaultKMSTag)
	s.Require().NoError(pullImageWithRetry(ctx, s.client, tastoracontainertypes.NewImage(kmsImage, kmsTag, "")),
		"failed to pull %s:%s", kmsImage, kmsTag)
	job := tastoracontainertypes.NewJob(s.logger, s.client, networkName, t.Name(), kmsImage, kmsTag)
	// kms creates identity.json on start.
	kms, err := job.Start(ctx, []string{"kms", "--home", "/kms", "start", "--allow-fresh-state", cfg.Genesis.ChainID},
		// kms runs as the test's user, so t.TempDir can remove what it writes.
		tastoracontainertypes.Options{User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), Binds: []string{kmsHome + ":/kms"}})
	s.Require().NoError(err, "failed to start kms")
	t.Cleanup(func() {
		if err := kms.Stop(10 * time.Second); err != nil {
			t.Logf("Error stopping kms: %v", err)
		}
	})

	// The node keeps a throwaway key, so a block it proposes with the
	// validator's address can only be signed by kms.
	throwaway, err := cmtjson.MarshalIndent(privval.NewFilePV(ed25519.GenPrivKey(), "", "").Key, "", "  ")
	s.Require().NoError(err)
	// Stop it before writing its files: WriteFile chowns the whole volume,
	// which fails if the running node deletes a file mid-walk.
	s.Require().NoError(node.Stop(ctx), "failed to stop %s", node.Name())
	s.Require().NoError(node.WriteFile(ctx, "config/priv_validator_key.json", throwaway))
	s.Require().NoError(config.Modify(ctx, node, "config/config.toml", func(c *cometcfg.Config) {
		c.PrivValidatorListenAddr = fmt.Sprintf("tcp://0.0.0.0:%d", remoteSignerPort)
	}), "failed to set priv_validator_laddr")
	s.Require().NoError(node.Restart(ctx), "failed to restart %s with the remote signer", node.Name())

	startHeight, err := celestia.Height(ctx)
	s.Require().NoError(err)
	t.Logf("%s uses kms from height %d", node.Name(), startHeight)

	// The node reports the validator's key, which it now gets from kms.
	s.Require().NoError(wait.ForCondition(ctx, 2*time.Minute, time.Second, func() (bool, error) {
		status, err := node.Client.Status(ctx)
		if err != nil {
			return false, nil
		}
		return bytes.Equal(status.ValidatorInfo.PubKey.Bytes(), valKey.PubKey.Bytes()), nil
	}), "%s does not report the kms validator key", node.Name())

	// The validator proposes blocks again, and the other validators commit
	// them, so kms signed the proposals and their compact blocks.
	proposed := 0
	checked := startHeight
	s.Require().NoError(wait.ForCondition(ctx, 5*time.Minute, 2*time.Second, func() (bool, error) {
		h, err := celestia.Height(ctx)
		if err != nil {
			return false, nil
		}
		for ; checked < h; checked++ {
			height := checked + 1
			block, err := nodes[0].Client.Block(ctx, &height)
			if err != nil {
				return false, err
			}
			if bytes.Equal(block.Block.ProposerAddress, valKey.Address) {
				proposed++
			}
		}
		return proposed >= kmsProposals, nil
	}), "the kms-backed validator proposed %d blocks after height %d, want %d", proposed, startHeight, kmsProposals)

	t.Logf("the kms-backed validator proposed %d of the blocks after height %d", proposed, startHeight)
	signedRaw := strings.Count(s.containerLogs(ctx, kms.Name), "signed raw bytes")
	t.Logf("kms signed %d compact blocks", signedRaw)
	s.Require().Positive(signedRaw, "kms signed no compact block")
	s.Require().NotContains(s.containerLogs(ctx, node.Name()), "failed to sign compact block")

	s.Require().NoError(s.CheckLivenessFrom(ctx, celestia, startHeight), "validator liveness check failed")
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
