package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/celestiaorg/celestia-app/v12/app"
	cmtconfig "github.com/cometbft/cometbft/config"
	serverconfig "github.com/cosmos/cosmos-sdk/server/config"
	"github.com/joho/godotenv"
	"github.com/spf13/cobra"
)

const (
	EnvVarSSHKeyName             = "TALIS_SSH_KEY_NAME"
	EnvVarPubSSHKeyPath          = "TALIS_SSH_PUB_KEY_PATH"
	EnvVarSSHKeyPath             = "TALIS_SSH_KEY_PATH"
	EnvVarDigitalOceanToken      = "DIGITALOCEAN_TOKEN"
	EnvVarGoogleCloudProject     = "GOOGLE_CLOUD_PROJECT"
	EnvVarGoogleCloudKeyJSONPath = "GOOGLE_CLOUD_KEY_JSON_PATH"
	// S3 payload bucket env vars. AWS_* feed --provider=aws (real AWS S3,
	// no endpoint). DO_SPACES_* feed --provider=digitalocean/googlecloud.
	EnvVarAWSAccessKeyID          = "AWS_ACCESS_KEY_ID"
	EnvVarAWSSecretAccessKey      = "AWS_SECRET_ACCESS_KEY"
	EnvVarAWSRegion               = "AWS_DEFAULT_REGION"
	EnvVarAWSS3Bucket             = "AWS_S3_BUCKET"
	EnvVarDOSpacesAccessKeyID     = "DO_SPACES_ACCESS_KEY_ID"
	EnvVarDOSpacesSecretAccessKey = "DO_SPACES_SECRET_ACCESS_KEY"
	EnvVarDOSpacesRegion          = "DO_SPACES_REGION"
	EnvVarDOSpacesBucket          = "DO_SPACES_BUCKET"
	EnvVarDOSpacesEndpoint        = "DO_SPACES_ENDPOINT"
	EnvVarChainID                 = "CHAIN_ID"
)

func initCmd() *cobra.Command {
	var (
		rootDir             string
		srcRoot             string
		chainID             string
		experiment          string
		SSHPubKeyPath       string
		SSHKeyName          string
		tables              []string
		withObservability   bool
		provider            string
		observabilityRegion string
		observabilitySlug   string
		awsZone             string
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize the Talis network",
		Long:  "Initialize the Talis network with the provided configuration.",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Set default provider
			if provider == "" {
				provider = "digitalocean"
			}

			// Load .env if it exists otherwise ignore
			envPath := filepath.Join(rootDir, ".env")
			err := godotenv.Load(envPath)

			if err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("failed to load .env: %w", err)
			}

			// Validate provider if .env was loaded
			if err == nil {
				fmt.Println("✅ Loaded environment variables from .env")
				envProvider := os.Getenv("PROVIDER")
				if envProvider != "" && envProvider != provider {
					return fmt.Errorf("provider mismatch: .env has PROVIDER=%s but --provider=%s\nRegenerate with: talis init-env --provider %s",
						envProvider, provider, provider)
				}

				// Override SSH config from env vars if they exist
				if envSSHKeyName := os.Getenv(EnvVarSSHKeyName); envSSHKeyName != "" {
					SSHKeyName = envSSHKeyName
				}
			}

			if !cmd.Flags().Changed("ssh-pub-key-path") {
				SSHPubKeyPath = resolveSSHPubKeyPath("", SSHPubKeyPath)
			}

			if err := initDirs(rootDir); err != nil {
				return fmt.Errorf("failed to initialize directories: %w", err)
			}

			if err := CopyTalisScripts(rootDir, srcRoot); err != nil {
				return fmt.Errorf("failed to copy scripts: %w", err)
			}

			// todo: use the number of validators, bridges, and lights to create the config
			cfg := NewConfig(experiment, chainID, Provider(provider)).
				WithSSHPubKeyPath(SSHPubKeyPath).
				WithSSHKeyName(SSHKeyName)

			// If --with-observability is set, add a observability node and enable prometheus
			enablePrometheus := false
			if withObservability {
				switch provider {
				case "digitalocean":
					cfg = cfg.WithDigitalOceanObservability(observabilityRegion).
						WithDigitalOceanToken(os.Getenv(EnvVarDigitalOceanToken))
				case "googlecloud":
					cfg = cfg.WithGoogleCloudObservability(observabilityRegion).
						WithGoogleCloudProject(os.Getenv(EnvVarGoogleCloudProject)).
						WithGoogleCloudKeyJSONPath(os.Getenv(EnvVarGoogleCloudKeyJSONPath))
				case "aws":
					cfg = cfg.WithAWSObservability(observabilityRegion).
						WithAWSRegion(awsRegionFromEnv()).
						WithAWSZone(resolveAWSZone(awsZone))
				default:
					return fmt.Errorf("unknown provider %q (supported: digitalocean, googlecloud, aws)", provider)
				}
				enablePrometheus = true

				if observabilitySlug != "" && len(cfg.Observability) > 0 {
					cfg.Observability[0].Slug = observabilitySlug
				}
			} else if provider == "aws" {
				// Stamp AWSRegion / AWSZone so NewClient later routes to
				// AWSClient even when the user doesn't want an obs node.
				cfg = cfg.WithAWSRegion(awsRegionFromEnv()).
					WithAWSZone(resolveAWSZone(awsZone))
			}

			if err := cfg.Save(rootDir); err != nil {
				return fmt.Errorf("failed to save init config: %w", err)
			}

			// write the default config files that will be copied to the payload
			// for each validator unless otherwise overridden
			consensusConfig := app.DefaultConsensusConfig()
			consConfig := DefaultConfigProfile(consensusConfig, tables, enablePrometheus)
			cmtconfig.WriteConfigFile(filepath.Join(rootDir, "config.toml"), consConfig)

			// the sdk requires a global template be set just to save a toml file without panicking
			serverconfig.SetConfigTemplate(serverconfig.DefaultConfigTemplate)

			appconfig := app.DefaultAppConfig()
			appconfig.GRPC.Enable = true
			appconfig.GRPC.Address = "0.0.0.0:9091"

			// Enable app telemetry when observability is enabled
			if enablePrometheus {
				appconfig.Telemetry.Enabled = true
				appconfig.Telemetry.PrometheusRetentionTime = 60
				// Expose /metrics on the API server for Prometheus scraping.
				appconfig.API.Enable = true
				appconfig.API.Address = "tcp://0.0.0.0:1317"
			}

			serverconfig.WriteConfigFile(filepath.Join(rootDir, "app.toml"), appconfig)

			return nil
		},
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("failed to get user home directory: %v", err)
	}

	cmd.Flags().StringVarP(&rootDir, "directory", "d", ".", "root directory in which to initialize")
	cmd.Flags().StringVarP(&srcRoot, "src-root", "r", homeDir, "directory which is a repo root or home directory for celestia app")
	cmd.Flags().StringVarP(&chainID, "chainID", "c", "", "Chain ID (required)")
	_ = cmd.MarkFlagRequired("chainID")
	cmd.Flags().StringVarP(&experiment, "experiment", "e", "test", "the name of the experiment (required)")
	_ = cmd.MarkFlagRequired("experiment")
	cmd.Flags().StringArrayVarP(&tables, "tables", "t", []string{"consensus_round_state", "consensus_block", "mempool_tx"}, "the traces that will be collected")
	cmd.Flags().BoolVar(&withObservability, "with-observability", false, "add a observability node and enable Prometheus on validators")
	cmd.Flags().StringVarP(&provider, "provider", "p", "digitalocean", "compute provider (digitalocean, googlecloud, aws); also selects S3 env-var prefix (AWS_* vs DO_SPACES_*)")
	cmd.Flags().StringVar(&observabilityRegion, "observability-region", "random", "region for the observability node — set to match your validator region to reduce scrape latency")
	cmd.Flags().StringVar(&observabilitySlug, "observability-slug", "", "instance size for the observability node (default: provider's default — "+DODefaultObservabilitySlug+" for DigitalOcean, "+GCDefaultObservabilityMachineType+" for Google Cloud, "+AWSDefaultObservabilityInstanceType+" for AWS)")
	cmd.Flags().StringVar(&awsZone, "aws-zone", "", "availability zone for AWS instances (default: "+AWSDefaultZone+"). All AWS instances share this AZ + a cluster placement group for free intra-AZ traffic and low latency.")

	defaultKeyPath := filepath.Join(homeDir, ".ssh", "id_ed25519.pub")
	cmd.Flags().StringVarP(&SSHPubKeyPath, "ssh-pub-key-path", "s", defaultKeyPath, "path to the user's SSH public key")

	user, err := user.Current()
	if err != nil {
		log.Fatalf("failed to get current user: %v", err)
	}
	defaultKeyName := user.Username
	cmd.Flags().StringVarP(&SSHKeyName, "ssh-key-name", "n", defaultKeyName, "name for the SSH key")

	return cmd
}

func DefaultConfigProfile(cfg *cmtconfig.Config, tables []string, enablePrometheus bool) *cmtconfig.Config {
	// Most mainnet nodes run goleveldb (the historical default), so talis
	// experiments use it too instead of celestia-core's pebbledb default.
	cfg.DBBackend = "goleveldb"
	cfg.Instrumentation.TracingTables = strings.Join(tables, ",")
	cfg.Instrumentation.TraceType = "local"
	cfg.Instrumentation.Prometheus = enablePrometheus
	cfg.Instrumentation.PrometheusListenAddr = ":26660"
	cfg.RPC.ListenAddress = "tcp://0.0.0.0:26657"
	cfg.RPC.GRPCListenAddress = "tcp://0.0.0.0:9090"
	return cfg
}

func initDirs(rootDir string) error {
	// 1) create the sub‑directories
	for _, d := range []string{"payload", "data", "scripts"} {
		dir := filepath.Join(rootDir, d)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create %s: %w", dir, err)
		}
	}

	return nil
}

// CopyTalisScripts copies the talis scripts directory into destDir.
// It checks multiple possible locations for the scripts.
func CopyTalisScripts(destDir string, root string) error {
	candidates := []string{
		// here root can have different meanings
		// repo root:
		filepath.Join(root, "tools", "talis", "scripts"),
		// root of all repos:
		filepath.Join(root, "celestia-app", "tools", "talis", "scripts"),
		// legacy root with src:
		filepath.Join(root, "src", "celestia-app", "tools", "talis", "scripts"),
	}

	var src string
	for _, candidate := range candidates {
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			src = candidate
			break
		}
	}

	// Fallback to git clone if not found locally
	if src == "" {
		tmp, err := os.MkdirTemp("", "celestia-scripts-*")
		if err != nil {
			return fmt.Errorf("mktemp: %w", err)
		}
		defer os.RemoveAll(tmp)

		repo := "https://github.com/celestiaorg/celestia-app.git"
		cmd := exec.Command("git", "clone", "--depth=1", repo, tmp)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git clone failed: %w", err)
		}

		src = filepath.Join(tmp, "tools", "talis", "scripts")
	}

	// copy directory tree including subdirectories
	return copyDir(src, filepath.Join(destDir, "scripts"))
}

// copyDir recursively copies a directory tree, attempting to preserve permissions.
func copyDir(src string, dest string) error {
	// walk through source
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		target := filepath.Join(dest, rel)

		if info.IsDir() {
			// create directory
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			return nil
		}

		// it's a file; copy it
		return copyFile(path, target, info.Mode())
	})
}

// copyFile copies a single file from src to dest, preserving permissions and creating parent directories if needed.
func copyFile(srcFile, destFile string, perm os.FileMode) (err error) {
	destDir := filepath.Dir(destFile)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("failed to create parent directory %s: %w", destDir, err)
	}

	src, err := os.Open(srcFile)
	if err != nil {
		return fmt.Errorf("failed to open source file %s: %w", srcFile, err)
	}
	defer src.Close()

	dest, err := os.OpenFile(destFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("failed to open destination file %s: %w", destFile, err)
	}
	defer func() {
		if closeErr := dest.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to close destination file %s: %w", destFile, closeErr))
		}
	}()

	// OpenFile sets the mode only of a file that it creates. Remove the
	// permissions that perm does not have, but do not add any.
	info, err := dest.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", destFile, err)
	}
	if mode := info.Mode().Perm(); mode&^perm != 0 {
		if err := dest.Chmod(mode & perm); err != nil {
			return fmt.Errorf("failed to set the mode of %s: %w", destFile, err)
		}
	}

	if _, err = io.Copy(dest, src); err != nil {
		return fmt.Errorf("failed to copy data: %w", err)
	}

	return nil
}
