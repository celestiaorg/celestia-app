package docker_e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tastoracontainertypes "github.com/celestiaorg/tastora/framework/docker/container"
	tastoradockertypes "github.com/celestiaorg/tastora/framework/docker/cosmos"
	"github.com/celestiaorg/tastora/framework/testutil/config"
	"github.com/celestiaorg/tastora/framework/testutil/wait"
	cometcfg "github.com/cometbft/cometbft/config"
	"github.com/cometbft/cometbft/crypto/ed25519"
	cmtjson "github.com/cometbft/cometbft/libs/json"
	"github.com/cometbft/cometbft/privval"
	cmttypes "github.com/cometbft/cometbft/types"

	"celestiaorg/celestia-app/test/docker-e2e/dockerchain"
)

const (
	// tmkmsImageEnvVar overrides the tmkms image. `make build-docker-tmkms`
	// builds the default one from docker/tmkms/Dockerfile.
	tmkmsImageEnvVar = "TMKMS_IMAGE"
	tmkmsImage       = "tmkms"
	tmkmsTag         = "0.15.0"

	// tmkmsValidatorIndex is the validator whose consensus key tmkms holds.
	tmkmsValidatorIndex = 0
	// tmkmsPrivValPort is the port where the validator listens for tmkms. It
	// is the port that validators conventionally use for tmkms, so the test
	// also shows that it does not clash with the privval gRPC endpoint.
	tmkmsPrivValPort = 26659
	// tmkmsCheckBlocks is the number of blocks in which the test expects
	// signatures from the tmkms validator.
	tmkmsCheckBlocks = 15
)

// TestTMKMS runs a validator that signs with tmkms (softsign backend) instead
// of a local priv_validator_key.json. It proves that celestia-app works with
// tmkms: the validator must sign proposals, prevotes, precommits and the raw
// bytes of the block propagation reactor through tmkms.
//
// The validator's own priv_validator_key.json holds a different (decoy) key.
// If the node signed with its local key, its address would not match the
// genesis validator and the test would fail.
func (s *CelestiaTestSuite) TestTMKMS() {
	t := s.T()
	if testing.Short() {
		t.Skip("skipping in short mode")
	}

	ctx := context.TODO()
	cfg := dockerchain.DefaultConfig(s.client, s.network)

	validator, ok := cfg.Genesis.Validator(tmkmsValidatorIndex)
	s.Require().True(ok, "validator %d should exist", tmkmsValidatorIndex)
	consensusKey := validator.PrivateKey()
	consensusKeyJSON, err := cmtjson.MarshalIndent(consensusKey, "", "  ")
	s.Require().NoError(err)

	decoyKey := privval.NewFilePV(ed25519.GenPrivKey(), "", "").Key
	decoyKeyJSON, err := cmtjson.MarshalIndent(decoyKey, "", "  ")
	s.Require().NoError(err)

	nodeBuilders, err := dockerchain.NodeConfigBuilders(cfg)
	s.Require().NoError(err)
	nodes := make([]tastoradockertypes.ChainNodeConfig, len(nodeBuilders))
	for i, b := range nodeBuilders {
		if i == tmkmsValidatorIndex {
			b.WithPrivValidatorKey(decoyKeyJSON)
		}
		nodes[i] = b.Build()
	}

	celestia, err := dockerchain.NewCelestiaChainBuilder(t, cfg).
		WithNodes(nodes...).
		WithPostInit(func(ctx context.Context, node *tastoradockertypes.ChainNode) error {
			if node.Index != tmkmsValidatorIndex {
				return nil
			}
			return config.Modify(ctx, node, "config/config.toml", func(cfg *cometcfg.Config) {
				cfg.PrivValidatorListenAddr = fmt.Sprintf("tcp://0.0.0.0:%d", tmkmsPrivValPort)
			})
		}).
		Build(ctx)
	s.Require().NoError(err, "failed to build chain")

	t.Cleanup(func() {
		if err := celestia.Remove(ctx); err != nil {
			t.Logf("Error removing chain: %v", err)
		}
	})

	// The validator asks the signer for its public key when it starts, so
	// tmkms must already be dialing it. tmkms retries every second until the
	// validator's container is up. The address has no peer ID because the
	// validator uses a new random key for each privval connection.
	tmkmsNode := celestia.Nodes()[tmkmsValidatorIndex]
	kmsContainer := s.startTMKMS(ctx, cfg.Genesis.ChainID, consensusKeyJSON,
		fmt.Sprintf("tcp://%s:%d", tmkmsNode.HostName(), tmkmsPrivValPort))

	s.Require().NoError(celestia.Start(ctx), "failed to start chain (tmkms logs:\n%s)", s.containerLogs(ctx, kmsContainer))

	status, err := tmkmsNode.Client.Status(ctx)
	s.Require().NoError(err)
	s.Require().Equal(consensusKey.Address, status.ValidatorInfo.Address,
		"validator %d does not sign with the tmkms key", tmkmsValidatorIndex)
	s.Require().NotEqual(decoyKey.Address, status.ValidatorInfo.Address,
		"validator %d signs with its local key", tmkmsValidatorIndex)

	startHeight, err := celestia.Height(ctx)
	s.Require().NoError(err)
	s.Require().NoError(wait.ForBlocks(ctx, tmkmsCheckBlocks, celestia))
	s.requireSignedEveryCommit(ctx, tmkmsNode, consensusKey.Address, startHeight+1, startHeight+tmkmsCheckBlocks)

	s.Require().NoError(s.CheckLiveness(ctx, celestia), "validator liveness check failed")

	// Every kind of request that a celestia-core validator sends must reach
	// tmkms. "raw bytes" are the block propagation reactor's commitments.
	logs := s.containerLogs(ctx, kmsContainer)
	for _, signed := range []string{"signed Proposal", "signed Prevote", "signed Precommit", "signed raw bytes"} {
		s.Require().Contains(logs, signed, "tmkms did not sign any %q request; logs:\n%s", signed, logs)
	}
}

// startTMKMS starts a tmkms container that holds consensusKeyJSON (in
// priv_validator_key.json format) and signs for the validator at validatorAddr.
// It returns the container name.
func (s *CelestiaTestSuite) startTMKMS(ctx context.Context, chainID string, consensusKeyJSON []byte, validatorAddr string) string {
	t := s.T()

	image, tag := tmkmsImage, tmkmsTag
	if override := os.Getenv(tmkmsImageEnvVar); override != "" {
		image, tag = splitImageRef(override)
	}
	_, err := s.client.ImageInspect(ctx, image+":"+tag)
	s.Require().NoError(err, "tmkms image %s:%s not found; build it with `make build-docker-tmkms` or set %s", image, tag, tmkmsImageEnvVar)

	networkName, err := getNetworkNameFromID(ctx, s.client, s.network)
	s.Require().NoError(err)

	tmkmsConfig := fmt.Sprintf(`[[chain]]
id = %[1]q
key_format = { type = "bech32", account_key_prefix = "celestiapub", consensus_key_prefix = "celestiavalconspub" }
state_file = "/tmkms/state/priv_validator_state.json"

[[validator]]
addr = %[2]q
chain_id = %[1]q
reconnect = true
secret_key = "/tmkms/kms-identity.key"
protocol_version = "v0.38"

[[providers.softsign]]
chain_ids = [%[1]q]
key_type = "consensus"
path = "/tmkms/consensus.key"
`, chainID, validatorAddr)

	// Follow the documented operator flow: import priv_validator_key.json into
	// a softsign key, then remove the JSON file.
	script := strings.Join([]string{
		"set -e",
		"mkdir -p /tmkms/state",
		`printf '%s' "$TMKMS_CONFIG" > /tmkms/tmkms.toml`,
		`printf '%s' "$PRIV_VALIDATOR_KEY" > /tmkms/priv_validator_key.json`,
		"tmkms softsign import /tmkms/priv_validator_key.json /tmkms/consensus.key",
		"rm /tmkms/priv_validator_key.json",
		"tmkms softsign keygen -t consensus /tmkms/kms-identity.key",
		"exec tmkms start -c /tmkms/tmkms.toml",
	}, "\n")

	job := tastoracontainertypes.NewJob(s.logger, s.client, networkName, t.Name(), image, tag)
	container, err := job.Start(ctx, []string{"sh", "-c", script}, tastoracontainertypes.Options{
		Env: []string{
			"TMKMS_CONFIG=" + tmkmsConfig,
			"PRIV_VALIDATOR_KEY=" + string(consensusKeyJSON),
		},
	})
	s.Require().NoError(err, "failed to start tmkms container")
	t.Logf("tmkms container %s signs for %s", container.Name, validatorAddr)

	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("tmkms logs:\n%s", s.containerLogs(context.Background(), container.Name))
		}
		if err := container.Stop(10 * time.Second); err != nil {
			t.Logf("Error stopping tmkms container: %v", err)
		}
	})
	return container.Name
}

// requireSignedEveryCommit fails the test unless address signed the commit
// of every height in [from, to].
func (s *CelestiaTestSuite) requireSignedEveryCommit(ctx context.Context, node *tastoradockertypes.ChainNode, address cmttypes.Address, from, to int64) {
	for height := from; height <= to; height++ {
		commit, err := node.Client.Commit(ctx, &height)
		s.Require().NoError(err, "failed to get commit at height %d", height)

		signed := false
		for _, sig := range commit.Commit.Signatures {
			if sig.BlockIDFlag == cmttypes.BlockIDFlagCommit && bytes.Equal(sig.ValidatorAddress, address) {
				signed = true
				break
			}
		}
		s.Require().True(signed, "validator %s did not sign the commit at height %d", address, height)
	}
}

// splitImageRef splits an image reference into repository and tag. The tag is
// "latest" when ref has none. A colon before the last "/" belongs to a
// registry host, such as localhost:5000/tmkms, so it is not a tag separator.
func splitImageRef(ref string) (repository, tag string) {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}
