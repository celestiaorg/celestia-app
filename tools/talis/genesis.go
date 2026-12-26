package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	"github.com/celestiaorg/celestia-app/v13/test/util/genesis"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/spf13/cobra"
)

const (
	chainIDFlag = "chainID"
	rootDirFlag = "directory"
)

// generateCmd is the Cobra command for creating the payload for the experiment.
func generateCmd() *cobra.Command {
	var (
		rootDir                       string
		chainID                       string // will overwrite that in the config
		squareSize                    int
		consensusKeyType              string
		buildDirPath                  string
		appBinaryPath                 string
		nodeBinaryPath                string
		txsimBinaryPath               string
		latencyMonitorBinaryPath      string
		fibreBinaryPath               string
		fibreTxsimBinaryPath          string
		fibreReaderBinaryPath         string
		observabilityDirPath          string
		useMainnetStakingDistribution bool
		stakingWeightsCSV             string
		fibreBudgetGiB                int
		fibreShardRetention           time.Duration
		fibreAccounts                 int
		encoderFibreAccounts          int
	)
	cmd := &cobra.Command{
		Use:   "genesis",
		Short: "Create a genesis for the network.",
		Long:  "Create a genesis for the network along with everything else needed to start the network. Call this only after init and add.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfig(rootDir)
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if chainID != "" {
				cfg = cfg.WithChainID(chainID)
			}

			stakingWeights, err := parseStakingWeights(stakingWeightsCSV, len(cfg.Validators))
			if err != nil {
				return err
			}

			var fibreMods []genesis.Modifier
			if fibreBudgetGiB > 0 || fibreShardRetention > 0 {
				fibreMods = append(fibreMods, fibreParamsModifier(uint64(fibreBudgetGiB)<<30, fibreShardRetention))
			}

			n, err := NewNetwork(cfg.ChainID, squareSize, consensusKeyType, fibreMods...)
			if err != nil {
				return err
			}

			payloadDir := filepath.Join(rootDir, "payload")

			if err := os.RemoveAll(payloadDir); err != nil {
				return fmt.Errorf("failed to remove old payload directory: %w", err)
			}
			if err := os.RemoveAll(filepath.Join(rootDir, "encoder-payload")); err != nil {
				return fmt.Errorf("failed to remove old encoder-payload directory: %w", err)
			}
			if err := os.RemoveAll(filepath.Join(rootDir, "reader-payload")); err != nil {
				return fmt.Errorf("failed to remove old reader-payload directory: %w", err)
			}

			err = n.createPayload(cfg.Validators, cfg.Encoders, payloadDir, useMainnetStakingDistribution, stakingWeights, fibreAccounts, encoderFibreAccounts)
			if err != nil {
				return fmt.Errorf("failed to create payload: %w", err)
			}

			srcAppConfig := filepath.Join(rootDir, "app.toml")

			for _, v := range cfg.Validators {
				valDir := filepath.Join(payloadDir, v.Name)
				// Note: per-validator config.toml is written by Network.InitNodes
				// with the correct persistent_peers list. Don't overwrite it
				// here — that would clobber the peer list and the chain comes
				// up with zero peers.

				if err := copyFile(srcAppConfig, filepath.Join(valDir, "app.toml"), 0o755); err != nil {
					return fmt.Errorf("failed to copy app.toml: %w", err)
				}
			}

			if err := copyDir(filepath.Join(rootDir, "scripts"), filepath.Join(rootDir, "payload")); err != nil {
				return fmt.Errorf("failed to copy scripts: %w", err)
			}

			buildDest := filepath.Join(payloadDir, "build")
			if buildDirPath != "" {
				info, err := os.Stat(buildDirPath)
				if err != nil {
					return fmt.Errorf("failed to stat build directory %q: %w", buildDirPath, err)
				}
				if !info.IsDir() {
					return fmt.Errorf("build path %q is not a directory", buildDirPath)
				}
				if err := copyDir(buildDirPath, buildDest); err != nil {
					return fmt.Errorf("failed to copy build directory: %w", err)
				}
			} else {
				if err := copyFile(appBinaryPath, filepath.Join(buildDest, "celestia-appd"), 0o755); err != nil {
					return fmt.Errorf("failed to copy app binary: %w", err)
				}

				if err := copyFile(nodeBinaryPath, filepath.Join(buildDest, "celestia"), 0o755); err != nil {
					log.Println("failed to copy celestia binary, bridge and light nodes will not be able to start")
				}

				if err := copyFile(txsimBinaryPath, filepath.Join(buildDest, "txsim"), 0o755); err != nil {
					return fmt.Errorf("failed to copy txsim binary: %w", err)
				}

				// Copy latency monitor binary
				if err := copyFile(latencyMonitorBinaryPath, filepath.Join(buildDest, "latency-monitor"), 0o755); err != nil {
					log.Printf("failed to copy latency monitor binary: %v", err)
				}

				// Copy fibre server binary
				if err := copyFile(fibreBinaryPath, filepath.Join(buildDest, "fibre"), 0o755); err != nil {
					log.Printf("failed to copy fibre binary: %v", err)
				}

				// Copy fibre-txsim binary
				if err := copyFile(fibreTxsimBinaryPath, filepath.Join(buildDest, "fibre-txsim"), 0o755); err != nil {
					log.Printf("failed to copy fibre-txsim binary: %v", err)
				}
			}

			if err := writeAWSEnv(filepath.Join(payloadDir, "vars.sh"), cfg); err != nil {
				return fmt.Errorf("failed to write aws env: %w", err)
			}

			if err := stageObservabilityPayload(cfg, observabilityDirPath, payloadDir); err != nil {
				return fmt.Errorf("failed to stage observability payload: %w", err)
			}

			// Stage encoder payload: copy binaries, genesis, and vars to the
			// encoder-payload directory so deploy can create a lightweight tar.
			if len(cfg.Encoders) > 0 {
				if err := stageEncoderPayload(rootDir, payloadDir, appBinaryPath, fibreTxsimBinaryPath, buildDirPath); err != nil {
					return fmt.Errorf("failed to stage encoder payload: %w", err)
				}
			}

			// Stage reader payload: copy the fibre-reader binary to the
			// reader-payload directory.
			if len(cfg.Readers) > 0 {
				if err := stageReaderPayload(rootDir, fibreReaderBinaryPath, buildDirPath); err != nil {
					return fmt.Errorf("failed to stage reader payload: %w", err)
				}
			}

			return cfg.Save(rootDir)
		},
	}

	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			panic("failed to determine home dir: " + err.Error())
		}
		gopath = filepath.Join(home, "go")
	}
	gopath = filepath.Join(gopath, "bin")

	cmd.Flags().StringVarP(&chainID, chainIDFlag, "c", "", "Override the chainID in the config")
	cmd.Flags().StringVarP(&rootDir, rootDirFlag, "d", ".", "root directory in which to initialize (default is the current directory)")
	cmd.Flags().StringVar(&consensusKeyType, "consensus-key-type", ed25519.KeyType, "Validator consensus keys (ed25519 or ml_dsa_65)")
	cmd.Flags().IntVarP(&squareSize, "ods-size", "s", appconsts.SquareSizeUpperBound, "The size of the ODS for the network (make sure to also build a celestia-app binary with a greater SquareSizeUpperBound)")
	cmd.Flags().StringVarP(&buildDirPath, "build-dir", "b", "", "directory containing binaries to include in the payload")
	cmd.Flags().StringVarP(&appBinaryPath, "app-binary", "a", filepath.Join(gopath, "celestia-appd"), "app binary to include in the payload (assumes the binary is installed")
	cmd.Flags().StringVarP(&nodeBinaryPath, "node-binary", "n", filepath.Join(gopath, "celestia"), "node binary to include in the payload (assumes the binary is installed")
	cmd.Flags().StringVarP(&txsimBinaryPath, "txsim-binary", "t", filepath.Join(gopath, "txsim"), "txsim binary to include in the payload (assumes the binary is installed)")
	cmd.Flags().StringVar(&latencyMonitorBinaryPath, "latency-monitor-binary", filepath.Join(gopath, "latency-monitor"), "latency monitor binary to include in the payload")
	cmd.Flags().StringVar(&fibreBinaryPath, "fibre-binary", filepath.Join(gopath, "fibre"), "fibre server binary to include in the payload")
	cmd.Flags().StringVar(&fibreTxsimBinaryPath, "fibre-txsim-binary", filepath.Join(gopath, "fibre-txsim"), "fibre-txsim binary to include in the payload")
	cmd.Flags().StringVar(&fibreReaderBinaryPath, "fibre-reader-binary", filepath.Join(gopath, "fibre-reader"), "fibre-reader binary to include in the reader payload")
	cmd.Flags().StringVar(&observabilityDirPath, "observability-dir", "", "path to observability directory containing docker-compose, Prometheus config, and scripts (required if observability nodes are configured)")
	cmd.Flags().BoolVarP(&useMainnetStakingDistribution, "mainnet-staking-distribution", "m", false, "replace the default uniform staking distribution with the actual mainnet distribution")
	cmd.Flags().StringVar(&stakingWeightsCSV, "staking-weights", "", "comma-separated per-validator staking weights, e.g. 50,25,13,12; overrides the uniform/mainnet distribution (count must match the number of validators)")
	cmd.Flags().IntVar(&fibreBudgetGiB, "fibre-full-stake-budget-gib", 0, "override the fibre FullStakeStorageBudget genesis param, in GiB (0 = module default)")
	cmd.Flags().DurationVar(&fibreShardRetention, "fibre-shard-retention", 0, "override the fibre ShardRetention genesis param, e.g. 10m (0 = module default)")
	cmd.Flags().IntVar(&fibreAccounts, "fibre-accounts", 1, "number of pre-funded fibre accounts to create per validator")
	cmd.Flags().IntVar(&encoderFibreAccounts, "encoder-fibre-accounts", 1, "number of pre-funded fibre accounts to create per encoder instance")

	return cmd
}

// createPayload takes ips created by pulumi and the path to the payload directory
// to create the payload required for the experiment.
func (n *Network) createPayload(ips, encoders []Instance, ppath string, useMainnetDistribution bool, stakingWeights []int64, fibreAccounts, encoderFibreAccounts int) error {
	stake := int64(genesis.DefaultInitialBalance) / 2
	for index, info := range ips {
		switch {
		case len(stakingWeights) > 0:
			// Scale so weight 100 equals the uniform default stake; the ratios
			// between validators are exactly the given weights.
			stake = int64(genesis.DefaultInitialBalance) / 200 * stakingWeights[index]
		case useMainnetDistribution:
			stake = getMainnetStake(index)
		}
		err := n.AddValidator(
			info.Name,
			info.PublicIP,
			ppath,
			info.Region,
			stake,
			fibreAccounts,
		)
		if err != nil {
			return err
		}
	}

	// Create encoder-payload directory and keyrings for each encoder.
	// Encoder keyrings are stored in <ppath>/../encoder-payload/<encoder-name>/
	// so that a separate, lighter tar can be built during deploy.
	encoderPayloadDir := filepath.Join(filepath.Dir(ppath), "encoder-payload")
	if len(encoders) > 0 {
		if err := os.MkdirAll(encoderPayloadDir, 0o755); err != nil {
			return fmt.Errorf("failed to create encoder-payload dir: %w", err)
		}
	}
	for _, enc := range encoders {
		if err := n.AddEncoder(enc.Name, encoderPayloadDir, encoderFibreAccounts); err != nil {
			return fmt.Errorf("failed to add encoder %s: %w", enc.Name, err)
		}
	}

	if err := n.InitNodes(ppath); err != nil {
		return err
	}
	return n.SaveAddressBook(ppath, n.Peers())
}

// parseStakingWeights parses a comma-separated list of positive per-validator
// staking weights (e.g. "50,25,13,12"). An empty string returns nil, leaving the
// uniform or mainnet distribution in effect. The count must match numValidators.
func parseStakingWeights(csv string, numValidators int) ([]int64, error) {
	if csv == "" {
		return nil, nil
	}
	parts := strings.Split(csv, ",")
	weights := make([]int64, 0, len(parts))
	for _, p := range parts {
		w, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
		if err != nil || w <= 0 {
			return nil, fmt.Errorf("invalid staking weight %q: must be a positive integer", p)
		}
		weights = append(weights, w)
	}
	if len(weights) != numValidators {
		return nil, fmt.Errorf("staking-weights has %d entries but there are %d validators", len(weights), numValidators)
	}
	return weights, nil
}

// mainnetVotingPowers contains the Celestia mainnet staking distribution for more
// realistic tests: the bonded tokens (utia) of every active validator, largest
// first, so each validator's voting power is the same as on mainnet.
var mainnetVotingPowers []int64

// getMainnetStake returns the mainnet stake for the validator at index. Indices
// past the active set reuse the smallest stake.
func getMainnetStake(index int) int64 {
	if index < 0 {
		return 0
	}
	if len(mainnetVotingPowers) == 0 {
		// Bonded validators on mainnet at height 16,960,417 (2026-12-19).
		mainnetVotingPowers = []int64{
			56489060696171, 25880307434706, 23187947134486, 21397543289402, 17740968405770, 17077119710844,
			16098769699451, 12425260323295, 11287793105415, 10031202476332, 9956278173398, 8814559964434,
			8750265174982, 8242232780146, 8003562054741, 7803003812125, 7352186300393, 7148554125118,
			6841676838254, 6668214811855, 5997907263876, 5957435045265, 5799731432396, 5672743282763,
			5664275266483, 5394666343200, 5103898558092, 5089102120927, 5084757372151, 5078676518848,
			5068250232032, 5058095749952, 5042284847930, 5030492479220, 5023314903592, 5021977461450,
			5014991822368, 5005056923127, 5004648845851, 5003040662587, 5002970962500, 5001583621353,
			5000995437108, 5000521942037, 5000508050527, 5000388738291, 5000225860354, 5000208356291,
			5000173100445, 4657621073256, 4310896628831, 3941802982614, 3778621559080, 3386401452169,
			2127676551566, 1402876096447, 933035668402, 907645197797, 831200904732, 506574109579,
			456462995772, 414431418815, 276378038171, 246269979826, 231821618270, 160273543407,
			87563026929, 51982885359, 35540091161, 18446479587, 17444594837, 16891699498,
			16717629182, 8859369779, 8840507602, 8724408426, 8416915917, 8080346828,
			7343066103, 5976911992, 4513981669, 4511589604, 3537421625, 2878780442,
			2866552247, 2335412093, 2210071924, 1679649481, 1226713564, 594049732,
			163200000, 139000000, 71500000, 66303623, 57732939, 37100000,
		}
	}
	if index >= len(mainnetVotingPowers) {
		return mainnetVotingPowers[len(mainnetVotingPowers)-1]
	}
	return mainnetVotingPowers[index]
}

// stageEncoderPayload copies the binaries (celestia-appd, fibre-txsim), genesis,
// vars.sh, and an encoder_init.sh script into the encoder-payload directory so
// that the deploy step can create a lightweight tar for encoder instances.
func stageEncoderPayload(rootDir, payloadDir, appBinaryPath, fibreTxsimBinaryPath, buildDirPath string) error {
	encPayload := filepath.Join(rootDir, "encoder-payload")

	// Build directory with only the two binaries an encoder needs
	encBuild := filepath.Join(encPayload, "build")
	if err := os.MkdirAll(encBuild, 0o755); err != nil {
		return err
	}

	if buildDirPath != "" {
		for _, name := range []string{"celestia-appd", "fibre-txsim"} {
			src := filepath.Join(buildDirPath, name)
			if err := copyFile(src, filepath.Join(encBuild, name), 0o755); err != nil {
				return fmt.Errorf("copy %s from build dir: %w", name, err)
			}
		}
	} else {
		if err := copyFile(appBinaryPath, filepath.Join(encBuild, "celestia-appd"), 0o755); err != nil {
			return fmt.Errorf("copy celestia-appd: %w", err)
		}
		if err := copyFile(fibreTxsimBinaryPath, filepath.Join(encBuild, "fibre-txsim"), 0o755); err != nil {
			return fmt.Errorf("copy fibre-txsim: %w", err)
		}
	}

	// Copy genesis and vars.sh
	if err := copyFile(filepath.Join(payloadDir, "genesis.json"), filepath.Join(encPayload, "genesis.json"), 0o644); err != nil {
		return fmt.Errorf("copy genesis.json: %w", err)
	}
	if err := copyFile(filepath.Join(payloadDir, "vars.sh"), filepath.Join(encPayload, "vars.sh"), 0o600); err != nil {
		return fmt.Errorf("copy vars.sh: %w", err)
	}

	// Write the encoder init script
	return writeEncoderInitScript(filepath.Join(encPayload, "encoder_init.sh"))
}

// writeEncoderInitScript creates a minimal init script for encoder instances.
// Encoders only need the fibre-txsim binary, celestia-appd (for escrow deposits),
// a keyring, and genesis.
func writeEncoderInitScript(path string) error {
	script := `#!/bin/bash
set -euo pipefail

CELES_HOME="$HOME/.celestia-app"

export DEBIAN_FRONTEND=noninteractive
apt-get update -y -o Dpkg::Options::="--force-confdef" -o Dpkg::Options::="--force-confold"
apt-get install curl jq chrony --yes -o Dpkg::Options::="--force-confdef" -o Dpkg::Options::="--force-confold"

systemctl enable chrony
systemctl start chrony

# TCP BBR
modprobe tcp_bbr || true
sysctl -w net.core.default_qdisc=fq
sysctl -w net.ipv4.tcp_congestion_control=bbr
# Larger send buffers for uploads to far validators; keep the congestion
# window across idle gaps between blobs.
sysctl -w net.ipv4.tcp_wmem="4096 16384 33554432"
sysctl -w net.ipv4.tcp_slow_start_after_idle=0

# Install binaries
cp encoder-payload/build/celestia-appd /bin/celestia-appd
cp encoder-payload/build/fibre-txsim /bin/fibre-txsim

source encoder-payload/vars.sh

# Determine this encoder's directory from hostname (e.g. "encoder-0")
hostname=$(hostname)
parsed_hostname=$(echo "$hostname" | awk -F'-' '{print $1 "-" $2}')

# Set up celestia-app home with keyring + genesis
rm -rf "$CELES_HOME"
mkdir -p "$CELES_HOME/config"
cp encoder-payload/genesis.json "$CELES_HOME/config/genesis.json"
cp -r "encoder-payload/$parsed_hostname/keyring-test" "$CELES_HOME/"

echo "Encoder $parsed_hostname initialized"
`
	return os.WriteFile(path, []byte(script), 0o755)
}

// stageReaderPayload copies the fibre-reader binary into the reader-payload
// directory so deploy can create a lightweight tar for reader instances.
// Readers don't sign anything, so no keyring is staged.
func stageReaderPayload(rootDir, fibreReaderBinaryPath, buildDirPath string) error {
	rdrPayload := filepath.Join(rootDir, "reader-payload")

	rdrBuild := filepath.Join(rdrPayload, "build")
	if err := os.MkdirAll(rdrBuild, 0o755); err != nil {
		return err
	}

	if buildDirPath != "" {
		src := filepath.Join(buildDirPath, "fibre-reader")
		if err := copyFile(src, filepath.Join(rdrBuild, "fibre-reader"), 0o755); err != nil {
			return fmt.Errorf("copy fibre-reader from build dir: %w", err)
		}
	} else {
		if err := copyFile(fibreReaderBinaryPath, filepath.Join(rdrBuild, "fibre-reader"), 0o755); err != nil {
			return fmt.Errorf("copy fibre-reader: %w", err)
		}
	}

	return writeReaderInitScript(filepath.Join(rdrPayload, "reader_init.sh"))
}

// writeReaderInitScript creates a minimal init script for reader instances.
// Readers only need fibre-reader on PATH. They subscribe to the chain via
// cometbft RPC, so they don't need celestia-appd, genesis, or any
// per-validator state.
func writeReaderInitScript(path string) error {
	script := `#!/bin/bash
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update -y -o Dpkg::Options::="--force-confdef" -o Dpkg::Options::="--force-confold"
apt-get install curl jq chrony --yes -o Dpkg::Options::="--force-confdef" -o Dpkg::Options::="--force-confold"

systemctl enable chrony
systemctl start chrony

modprobe tcp_bbr || true
sysctl -w net.core.default_qdisc=fq
sysctl -w net.ipv4.tcp_congestion_control=bbr

cp reader-payload/build/fibre-reader /bin/fibre-reader

echo "Reader $(hostname) initialized"
`
	return os.WriteFile(path, []byte(script), 0o755)
}

func writeAWSEnv(varsPath string, cfg Config) (err error) {
	f, err := os.OpenFile(varsPath,
		os.O_APPEND|os.O_CREATE|os.O_WRONLY,
		0o600,
	)
	if err != nil {
		return fmt.Errorf("failed to open vars.sh for append: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to close vars.sh: %w", closeErr))
		}
	}()

	// vars.sh comes from the scripts directory with its mode.
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("failed to set the mode of vars.sh: %w", err)
	}

	exports := []string{
		fmt.Sprintf("export AWS_DEFAULT_REGION=%q\n", cfg.S3Config.Region),
		fmt.Sprintf("export AWS_ACCESS_KEY_ID=%q\n", cfg.S3Config.AccessKeyID),
		fmt.Sprintf("export AWS_SECRET_ACCESS_KEY=%q\n", cfg.S3Config.SecretAccessKey),
		fmt.Sprintf("export AWS_S3_BUCKET=%q\n", cfg.S3Config.BucketName),
		fmt.Sprintf("export AWS_S3_ENDPOINT=%q\n", cfg.S3Config.Endpoint),
		fmt.Sprintf("export CHAIN_ID=%q\n", cfg.ChainID),
	}

	for _, line := range exports {
		if _, err := f.WriteString(line); err != nil {
			return fmt.Errorf("failed to append to vars.sh: %w", err)
		}
	}

	return nil
}
