package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/digitalocean/godo"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

func upCmd() *cobra.Command {
	var rootDir string
	var cfgPath string
	var SSHPubKeyPath string
	var SSHKeyName string
	var DOAPIToken string
	var GCProject string
	var GCKeyJSONPath string
	var AWSRegion string
	var workers int

	cmd := &cobra.Command{
		Use:   "up",
		Short: "Uses the config to spin up a distributed network",
		Long:  "Initialize the Talis network with the provided configuration.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfigFile(filepath.Join(rootDir, cfgPath))
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if len(cfg.Validators) == 0 {
				return fmt.Errorf("no validators found in config")
			}

			// overwrite the config values if flags or env vars are set
			// flag > env > config
			cfg.SSHKeyName = resolveValue(SSHKeyName, EnvVarSSHKeyName, cfg.SSHKeyName)
			cfg.SSHPubKeyPath = resolveSSHPubKeyPath(SSHPubKeyPath, cfg.SSHPubKeyPath)
			cfg.DigitalOceanToken = resolveValue(DOAPIToken, EnvVarDigitalOceanToken, cfg.DigitalOceanToken)
			cfg.GoogleCloudProject = resolveValue(GCProject, EnvVarGoogleCloudProject, cfg.GoogleCloudProject)
			cfg.GoogleCloudKeyJSONPath = resolveValue(GCKeyJSONPath, EnvVarGoogleCloudKeyJSONPath, cfg.GoogleCloudKeyJSONPath)
			cfg.AWSRegion = resolveValue(AWSRegion, EnvVarAWSRegion, cfg.AWSRegion)

			if err := checkForRunningExperiments(cmd.Context(), cfg); err != nil {
				return err
			}

			client, err := NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			if err := client.Up(cmd.Context(), workers); err != nil {
				return fmt.Errorf("failed to spin up network: %w", err)
			}

			if err := client.GetConfig().SaveFile(filepath.Join(rootDir, cfgPath)); err != nil {
				return fmt.Errorf("failed to save config: %w", err)
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&SSHPubKeyPath, "ssh-pub-key-path", "s", "", "path to the user's SSH public key")
	cmd.Flags().StringVarP(&rootDir, "directory", "d", ".", "root directory in which to initialize")
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "config.json", "name of the config")
	cmd.Flags().StringVarP(&SSHKeyName, "ssh-key-name", "n", "", "name for the SSH key")
	cmd.Flags().StringVarP(&DOAPIToken, "do-api-token", "t", "", "digital ocean api token (defaults to config or env)")
	cmd.Flags().StringVar(&GCProject, "gc-project", "", "google cloud project (defaults to config or env)")
	cmd.Flags().StringVar(&GCKeyJSONPath, "gc-key-json-path", "", "path to google cloud service account key JSON file (defaults to config or env)")
	cmd.Flags().StringVar(&AWSRegion, "aws-region", "", "AWS default region for EC2 (defaults to config or AWS_DEFAULT_REGION)")
	cmd.Flags().IntVarP(&workers, "workers", "w", 10, "number of concurrent workers for parallel operations (should be > 0)")

	return cmd
}

func deployCmd() *cobra.Command {
	var (
		rootDir      string
		cfgPath      string
		SSHKeyPath   string
		directUpload bool
		skipUpload   bool
		ignoreFailed bool
		workers      int
	)

	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Uses the config to spin up a distributed network",
		Long:  "Initialize the Talis network with the provided configuration.",
		RunE: func(cmd *cobra.Command, args []string) error {
			tarPath := filepath.Join(rootDir, "payload.tar.gz")
			if !skipUpload {
				log.Printf("Compressing payload to %s\n", tarPath)
				tarCmd := tarCommand(tarPath, rootDir, "payload")
				tarCmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1") // suppress macOS ._* resource-fork files
				if output, err := tarCmd.CombinedOutput(); err != nil {
					return fmt.Errorf("failed to compress payload: %w, output: %s", err, string(output))
				}
				log.Printf("✅ Payload compressed to %s\n", tarPath)
			}

			cfg, err := LoadConfigFile(filepath.Join(rootDir, cfgPath))
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			if len(cfg.Validators) == 0 {
				return fmt.Errorf("no validators found in config")
			}

			log.Printf("Sending payload to validators...")
			if directUpload {
				if err := deployPayloadDirect(cfg.Validators, tarPath, SSHKeyPath, "/root", "payload/validator_init.sh", 7*time.Minute, workers); err != nil {
					if !ignoreFailed {
						return err
					}
					log.Printf("continuing despite validator deployment errors: %v", err)
				}
				if err := deployObservabilityIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload); err != nil {
					return err
				}
				if err := deployEncodersIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload, workers); err != nil {
					return err
				}
				return deployReadersIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload, workers)
			}
			if err := deployPayloadViaS3(cmd.Context(), cfg.Validators, tarPath, SSHKeyPath, "/root", "payload/validator_init.sh", 7*time.Minute, cfg.S3Config, skipUpload, workers); err != nil {
				if !ignoreFailed {
					return err
				}
				log.Printf("continuing despite validator deployment errors: %v", err)
			}
			if err := deployObservabilityIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload); err != nil {
				return err
			}
			if err := deployEncodersIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload, workers); err != nil {
				return err
			}
			return deployReadersIfConfigured(cmd.Context(), cfg, rootDir, SSHKeyPath, directUpload, skipUpload, workers)
		},
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("failed to get user home directory: %v", err)
	}
	defaultKeyPath := filepath.Join(homeDir, ".ssh", "id_ed25519")
	cmd.Flags().StringVarP(&SSHKeyPath, "ssh-pub-key-path", "s", defaultKeyPath, "path to the user's SSH key")
	cmd.Flags().StringVarP(&rootDir, "directory", "d", ".", "root directory in which to initialize")
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "config.json", "name of the config")
	cmd.Flags().BoolVar(&directUpload, "direct-payload-upload", false, "Upload payload directly to nodes instead of using S3")
	cmd.Flags().BoolVar(&skipUpload, "skip-payload-upload", false, "Skip compressing and uploading payloads to S3 and reuse the objects already in the bucket")
	cmd.Flags().BoolVar(&ignoreFailed, "ignore-failed-validators", false, "Continue deploying observability monitoring even if some validators fail")
	cmd.MarkFlagsMutuallyExclusive("direct-payload-upload", "skip-payload-upload")
	cmd.Flags().IntVarP(&workers, "workers", "w", 10, "number of concurrent workers for parallel operations (should be > 0)")

	return cmd
}

func deployObservabilityIfConfigured(ctx context.Context, cfg Config, rootDir, sshKeyPath string, directUpload, skipUpload bool) error {
	if len(cfg.Observability) == 0 {
		return nil
	}

	observabilityNode := cfg.Observability[0]

	observabilityTarPath := filepath.Join(rootDir, "observability-payload.tar.gz")
	if !skipUpload {
		log.Printf("Compressing observability payload to %s\n", observabilityTarPath)
		tarCmd := tarCommand(observabilityTarPath, filepath.Join(rootDir, "payload"), "observability")
		tarCmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1") // suppress macOS ._* resource-fork files
		if output, err := tarCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to compress observability payload: %w, output: %s", err, string(output))
		}
		log.Printf("✅ Observability payload compressed to %s\n", observabilityTarPath)
	}

	log.Printf("Sending observability payload to observability monitoring node...")
	var err error
	if directUpload {
		err = deployObservabilityPayloadDirect(observabilityNode, observabilityTarPath, sshKeyPath, "/root", 15*time.Minute)
	} else {
		err = deployObservabilityPayloadViaS3(ctx, observabilityNode, observabilityTarPath, sshKeyPath, "/root", 15*time.Minute, cfg.S3Config, skipUpload)
	}
	if err != nil {
		return err
	}

	printGrafanaInfo(observabilityNode, rootDir)
	return nil
}

// deployEncodersIfConfigured creates a lightweight encoder-payload tar and deploys
// it to all configured encoder instances.
func deployEncodersIfConfigured(ctx context.Context, cfg Config, rootDir, sshKeyPath string, directUpload, skipUpload bool, workers int) error {
	if len(cfg.Encoders) == 0 {
		return nil
	}

	encoderTarPath := filepath.Join(rootDir, "encoder-payload.tar.gz")
	if !skipUpload {
		encoderPayloadDir := filepath.Join(rootDir, "encoder-payload")
		if _, err := os.Stat(encoderPayloadDir); os.IsNotExist(err) {
			return fmt.Errorf("encoder-payload directory not found — run 'talis genesis' first")
		}

		log.Printf("Compressing encoder payload to %s\n", encoderTarPath)
		tarCmd := tarCommand(encoderTarPath, rootDir, "encoder-payload")
		tarCmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1")
		if output, err := tarCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to compress encoder payload: %w, output: %s", err, string(output))
		}
	}
	log.Printf("Sending encoder payload to %d encoder(s)...\n", len(cfg.Encoders))

	if directUpload {
		if err := deployPayloadDirect(cfg.Encoders, encoderTarPath, sshKeyPath, "/root", "encoder-payload/encoder_init.sh", 7*time.Minute, workers); err != nil {
			return fmt.Errorf("encoder deployment: %w", err)
		}
	} else {
		if err := deployPayloadViaS3(ctx, cfg.Encoders, encoderTarPath, sshKeyPath, "/root", "encoder-payload/encoder_init.sh", 7*time.Minute, cfg.S3Config, skipUpload, workers); err != nil {
			return fmt.Errorf("encoder deployment: %w", err)
		}
	}

	log.Printf("Encoder deployment complete\n")
	return nil
}

// deployReadersIfConfigured creates a lightweight reader-payload tar and deploys
// it to all configured reader instances. Mirrors the encoder pattern: each reader
// downloads the tar from S3 (or direct), extracts, and runs reader_init.sh which
// installs the fibre-reader binary.
func deployReadersIfConfigured(ctx context.Context, cfg Config, rootDir, sshKeyPath string, directUpload, skipUpload bool, workers int) error {
	if len(cfg.Readers) == 0 {
		return nil
	}

	readerTarPath := filepath.Join(rootDir, "reader-payload.tar.gz")
	if !skipUpload {
		readerPayloadDir := filepath.Join(rootDir, "reader-payload")
		if _, err := os.Stat(readerPayloadDir); os.IsNotExist(err) {
			return fmt.Errorf("reader-payload directory not found — run 'talis genesis' first")
		}

		log.Printf("Compressing reader payload to %s\n", readerTarPath)
		tarCmd := tarCommand(readerTarPath, rootDir, "reader-payload")
		tarCmd.Env = append(os.Environ(), "COPYFILE_DISABLE=1")
		if output, err := tarCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to compress reader payload: %w, output: %s", err, string(output))
		}
	}
	log.Printf("Sending reader payload to %d reader(s)...\n", len(cfg.Readers))

	if directUpload {
		if err := deployPayloadDirect(cfg.Readers, readerTarPath, sshKeyPath, "/root", "reader-payload/reader_init.sh", 7*time.Minute, workers); err != nil {
			return fmt.Errorf("reader deployment: %w", err)
		}
	} else {
		if err := deployPayloadViaS3(ctx, cfg.Readers, readerTarPath, sshKeyPath, "/root", "reader-payload/reader_init.sh", 7*time.Minute, cfg.S3Config, skipUpload, workers); err != nil {
			return fmt.Errorf("reader deployment: %w", err)
		}
	}

	log.Printf("Reader deployment complete\n")
	return nil
}

// tarCommand returns the command that packs dir/name into the gzipped archive.
// A payload holds validator keys and cloud credentials, so the archive is a new
// file that only its owner can read.
func tarCommand(archive, dir, name string) *exec.Cmd {
	return exec.Command("sh", "-c", `umask 077 && rm -f "$1" && exec tar -czf "$1" -C "$2" "$3"`, "tar", archive, dir, name)
}

// printGrafanaInfo prints the Grafana URL and a pointer to where credentials can be found.
func printGrafanaInfo(node Instance, rootDir string) {
	envPath := filepath.Join(rootDir, "payload", "observability", "docker", ".env")
	fmt.Println()
	fmt.Println("Grafana available at:")
	fmt.Printf("  http://%s:3000\n", node.PublicIP)
	fmt.Printf("  Credentials: admin / <password in %s>\n", envPath)
	fmt.Println()
}

// deployPayloadDirect copies a local archive to each remote host, unpacks it,
// and launches the specified remote script inside a detached tmux session.
// It runs all operations in parallel and returns an error if any host fails.
func deployPayloadDirect(
	ips []Instance,
	archivePath string, // e.g. "./payload.tar.gz"
	sshKeyPath string, // e.g. "~/.ssh/id_ed25519"
	remoteDir string, // e.g. "/root"
	remoteScript string, // e.g. "start.sh"
	timeout time.Duration, // per‐host timeout
	workers int, // number of concurrent workers
) error {
	var wg sync.WaitGroup
	errCh := make(chan error, len(ips))
	archiveFile := path.Base(archivePath)

	counter := atomic.Uint32{}

	workerChan := make(chan struct{}, workers)
	for _, inst := range ips {
		workerChan <- struct{}{}
		wg.Add(1)
		go func(inst Instance) {
			defer func() {
				<-workerChan
				wg.Done()
			}()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()

			scp := exec.CommandContext(ctx,
				"scp",
				"-i", sshKeyPath,
				"-o", "StrictHostKeyChecking=no",
				"-o", "UserKnownHostsFile=/dev/null",
				archivePath,
				fmt.Sprintf("root@%s:%s/", inst.PublicIP, remoteDir),
			)
			if out, err := scp.CombinedOutput(); err != nil {
				errCh <- fmt.Errorf("[%s:%s] scp error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
				return
			}

			log.Printf("sent payload to instance 📦 %s: %s\n", inst.Name, inst.PublicIP)

			remoteCmd := strings.Join([]string{
				// unpack
				fmt.Sprintf("tar -xzf %s -C %s", filepath.Join(remoteDir, archiveFile), remoteDir),
				// make sure script is executable
				fmt.Sprintf("chmod +x %s", filepath.Join(remoteDir, remoteScript)),
				// start in a named, detached tmux session
				fmt.Sprintf("tmux new-session -d -s app '%s'", filepath.Join(remoteDir, remoteScript)),
			}, " && ")

			ssh := exec.CommandContext(ctx,
				"ssh",
				"-i", sshKeyPath,
				"-o", "StrictHostKeyChecking=no",
				"-o", "UserKnownHostsFile=/dev/null",
				fmt.Sprintf("root@%s", inst.PublicIP),
				remoteCmd,
			)
			if out, err := ssh.CombinedOutput(); err != nil {
				errCh <- fmt.Errorf("[%s:%s] ssh error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
				return
			}
			log.Printf("started instance ✅ %s: %s (total %d/%d)\n", inst.Name, inst.PublicIP, counter.Add(1), len(ips))
		}(inst)
	}

	wg.Wait()
	close(errCh)

	var errs []error //nolint:prealloc
	for e := range errCh {
		errs = append(errs, e)
	}
	if len(errs) > 0 {
		var sb strings.Builder
		sb.WriteString("deployment errors:\n")
		for _, e := range errs {
			sb.WriteString("- " + e.Error() + "\n")
		}
		return errors.New(sb.String())
	}
	return nil
}

// deployPayloadViaS3 uploads the payload to S3 first, then has each node download it
func deployPayloadViaS3(
	ctx context.Context,
	ips []Instance,
	archivePath string,
	sshKeyPath string,
	remoteDir string,
	remoteScript string,
	timeout time.Duration,
	s3cfg S3Config,
	skipUpload bool,
	workers int,
) error {
	s3Client, err := createS3Client(ctx, Config{S3Config: s3cfg})
	if err != nil {
		return fmt.Errorf("failed to create S3 client: %w", err)
	}

	var s3URL string
	if skipUpload {
		s3URL, err = presignExistingS3Object(ctx, s3Client, s3cfg, filepath.Base(archivePath))
		if err != nil {
			return err
		}
		log.Printf("✅ Skipping upload, reusing %s already in S3\n", filepath.Base(archivePath))
	} else {
		log.Printf("Uploading payload to S3...\n")
		s3URL, err = uploadToS3(ctx, s3Client, s3cfg, archivePath)
		if err != nil {
			return fmt.Errorf("failed to upload to S3: %w", err)
		}
		// s3URL grants read access to the payload, so do not log it.
		log.Println("✅ Payload uploaded to S3")
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(ips))
	counter := atomic.Uint32{}
	workersChan := make(chan struct{}, workers)

	for _, inst := range ips {
		wg.Add(1)
		go func(inst Instance) {
			workersChan <- struct{}{}
			defer func() {
				wg.Done()
				<-workersChan
			}()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			archiveFile := filepath.Base(archivePath)
			remoteCmd := strings.Join([]string{
				fmt.Sprintf("curl -L '%s' -o %s", s3URL, filepath.Join(remoteDir, archiveFile)),
				fmt.Sprintf("tar -xzf %s -C %s", filepath.Join(remoteDir, archiveFile), remoteDir),
				fmt.Sprintf("chmod +x %s", filepath.Join(remoteDir, remoteScript)),
				fmt.Sprintf("tmux new-session -d -s app '%s'", filepath.Join(remoteDir, remoteScript)),
			}, " && ")

			ssh := exec.CommandContext(ctx,
				"ssh",
				"-i", sshKeyPath,
				"-o", "StrictHostKeyChecking=no",
				"-o", "UserKnownHostsFile=/dev/null",
				fmt.Sprintf("root@%s", inst.PublicIP),
				remoteCmd,
			)
			if out, err := ssh.CombinedOutput(); err != nil {
				errCh <- fmt.Errorf("[%s:%s] ssh error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
				return
			}
			log.Printf("started instance ✅ %s: %s (total %d/%d)\n", inst.Name, inst.PublicIP, counter.Add(1), len(ips))
		}(inst)
	}

	wg.Wait()
	close(errCh)

	errs := make([]error, 0)
	for e := range errCh {
		errs = append(errs, e)
	}
	if len(errs) > 0 {
		var sb strings.Builder
		sb.WriteString("deployment errors:\n")
		for _, e := range errs {
			sb.WriteString("- " + e.Error() + "\n")
		}
		return errors.New(sb.String())
	}
	return nil
}

// deployObservabilityPayloadDirect copies an observability archive to the observability monitoring host, unpacks it,
// installs prerequisites, and launches the observability stack in a detached tmux session.
func deployObservabilityPayloadDirect(
	inst Instance,
	archivePath string,
	sshKeyPath string,
	remoteDir string,
	timeout time.Duration,
) error {
	archiveFile := path.Base(archivePath)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	scp := exec.CommandContext(ctx,
		"scp",
		"-i", sshKeyPath,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		archivePath,
		fmt.Sprintf("root@%s:%s/", inst.PublicIP, remoteDir),
	)
	if out, err := scp.CombinedOutput(); err != nil {
		return fmt.Errorf("[%s:%s] scp error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
	}

	log.Printf("sent observability payload to instance 📦 %s: %s\n", inst.Name, inst.PublicIP)

	remoteCmd := strings.Join([]string{
		fmt.Sprintf("tar -xzf %s -C %s", filepath.Join(remoteDir, archiveFile), remoteDir),
		fmt.Sprintf("chmod +x %s %s",
			filepath.Join(remoteDir, "observability/install_metrics.sh"),
			filepath.Join(remoteDir, "observability/start_metrics.sh"),
		),
		filepath.Join(remoteDir, "observability/install_metrics.sh"),
		filepath.Join(remoteDir, "observability/start_metrics.sh"),
	}, " && ")

	ssh := exec.CommandContext(ctx,
		"ssh",
		"-i", sshKeyPath,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		fmt.Sprintf("root@%s", inst.PublicIP),
		remoteCmd,
	)
	if out, err := ssh.CombinedOutput(); err != nil {
		return fmt.Errorf("[%s:%s] ssh error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
	}
	log.Printf("started observability instance ✅ %s: %s\n", inst.Name, inst.PublicIP)

	return nil
}

// deployObservabilityPayloadViaS3 uploads the observability payload to S3 first, then has the node download it.
func deployObservabilityPayloadViaS3(
	ctx context.Context,
	inst Instance,
	archivePath string,
	sshKeyPath string,
	remoteDir string,
	timeout time.Duration,
	s3cfg S3Config,
	skipUpload bool,
) error {
	s3Client, err := createS3Client(ctx, Config{S3Config: s3cfg})
	if err != nil {
		return fmt.Errorf("failed to create S3 client: %w", err)
	}

	var s3URL string
	if skipUpload {
		s3URL, err = presignExistingS3Object(ctx, s3Client, s3cfg, filepath.Base(archivePath))
		if err != nil {
			return err
		}
		log.Printf("✅ Skipping upload, reusing %s already in S3\n", filepath.Base(archivePath))
	} else {
		log.Printf("Uploading observability payload to S3...\n")
		s3URL, err = uploadToS3(ctx, s3Client, s3cfg, archivePath)
		if err != nil {
			return fmt.Errorf("failed to upload observability payload to S3: %w", err)
		}
		log.Println("✅ Observability payload uploaded to S3")
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	archiveFile := filepath.Base(archivePath)
	remoteCmd := strings.Join([]string{
		fmt.Sprintf("curl -L '%s' -o %s", s3URL, filepath.Join(remoteDir, archiveFile)),
		fmt.Sprintf("tar -xzf %s -C %s", filepath.Join(remoteDir, archiveFile), remoteDir),
		fmt.Sprintf("chmod +x %s %s",
			filepath.Join(remoteDir, "observability/install_metrics.sh"),
			filepath.Join(remoteDir, "observability/start_metrics.sh"),
		),
		filepath.Join(remoteDir, "observability/install_metrics.sh"),
		filepath.Join(remoteDir, "observability/start_metrics.sh"),
	}, " && ")

	ssh := exec.CommandContext(ctx,
		"ssh",
		"-i", sshKeyPath,
		"-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null",
		fmt.Sprintf("root@%s", inst.PublicIP),
		remoteCmd,
	)
	if out, err := ssh.CombinedOutput(); err != nil {
		return fmt.Errorf("[%s:%s] ssh error in region %s: %v\n%s", inst.Name, inst.PublicIP, inst.Region, err, out)
	}
	log.Printf("started observability instance ✅ %s: %s\n", inst.Name, inst.PublicIP)

	return nil
}

func uploadToS3(ctx context.Context, client *s3.Client, cfg S3Config, localPath string) (string, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	filename := filepath.Base(localPath)
	transferClient := transfermanager.New(client)
	if _, err := transferClient.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket: &cfg.BucketName,
		Key:    &filename,
		Body:   file,
	}); err != nil {
		return "", fmt.Errorf("failed to upload file: %w", err)
	}

	return presignS3Object(ctx, client, cfg, filename)
}

// presignS3Object returns a presigned GET URL valid for an hour so remote
// hosts can curl the object without the bucket/object needing public-read
// ACLs. Works for real AWS S3 (where public access is blocked by default)
// and for S3-compatible providers like DigitalOcean Spaces.
func presignS3Object(ctx context.Context, client *s3.Client, cfg S3Config, filename string) (string, error) {
	presign := s3.NewPresignClient(client)
	req, err := presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: &cfg.BucketName,
		Key:    &filename,
	}, s3.WithPresignExpires(time.Hour))
	if err != nil {
		return "", fmt.Errorf("failed to presign GET: %w", err)
	}

	return req.URL, nil
}

// presignExistingS3Object verifies the object is already in the bucket before
// presigning, so a missing payload fails fast with a clear error instead of
// every node curling an S3 error response and failing to untar it.
func presignExistingS3Object(ctx context.Context, client *s3.Client, cfg S3Config, filename string) (string, error) {
	if _, err := client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: &cfg.BucketName,
		Key:    &filename,
	}); err != nil {
		return "", fmt.Errorf("%s not found in bucket %s, run deploy without --skip-payload-upload first: %w", filename, cfg.BucketName, err)
	}
	return presignS3Object(ctx, client, cfg, filename)
}

func downCmd() *cobra.Command {
	var rootDir string
	var cfgPath string
	var SSHPubKeyPath string
	var SSHKeyName string
	var DOAPIToken string
	var GCProject string
	var GCKeyJSONPath string
	var AWSRegion string
	var workers int
	var all bool

	cmd := &cobra.Command{
		Use:   "down",
		Short: "Uses the config to spin down a distributed network",
		Long:  "Destroys the Talis network with the provided configuration.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfigFile(filepath.Join(rootDir, cfgPath))
			if err != nil && !all {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// overwrite the config values if flags or env vars are set
			// flag > env > config
			cfg.DigitalOceanToken = resolveValue(DOAPIToken, EnvVarDigitalOceanToken, cfg.DigitalOceanToken)
			cfg.GoogleCloudProject = resolveValue(GCProject, EnvVarGoogleCloudProject, cfg.GoogleCloudProject)
			cfg.GoogleCloudKeyJSONPath = resolveValue(GCKeyJSONPath, EnvVarGoogleCloudKeyJSONPath, cfg.GoogleCloudKeyJSONPath)
			cfg.AWSRegion = resolveValue(AWSRegion, EnvVarAWSRegion, cfg.AWSRegion)

			if all {
				return destroyAllInstances(cmd.Context(), cfg, workers)
			}

			if len(cfg.Validators) == 0 {
				return fmt.Errorf("no validators found in config")
			}

			cfg.SSHKeyName = resolveValue(SSHKeyName, EnvVarSSHKeyName, cfg.SSHKeyName)
			cfg.SSHPubKeyPath = resolveSSHPubKeyPath(SSHPubKeyPath, cfg.SSHPubKeyPath)

			client, err := NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			if err := client.Down(cmd.Context(), workers); err != nil {
				return fmt.Errorf("failed to spin down network: %w", err)
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&SSHPubKeyPath, "ssh-pub-key-path", "s", "", "path to the user's SSH public key")
	cmd.Flags().StringVarP(&rootDir, "directory", "d", ".", "root directory in which to initialize")
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "config.json", "name of the config")
	cmd.Flags().StringVarP(&SSHKeyName, "ssh-key-name", "n", "", "name for the SSH key")
	cmd.Flags().StringVarP(&DOAPIToken, "do-api-token", "t", "", "digital ocean api token (defaults to config or env)")
	cmd.Flags().StringVar(&GCProject, "gc-project", "", "google cloud project (defaults to config or env)")
	cmd.Flags().StringVar(&GCKeyJSONPath, "gc-key-json-path", "", "path to google cloud service account key JSON file (defaults to config or env)")
	cmd.Flags().StringVar(&AWSRegion, "aws-region", "", "AWS default region for EC2 (defaults to config or AWS_DEFAULT_REGION)")
	cmd.Flags().IntVarP(&workers, "workers", "w", 10, "number of concurrent workers for parallel operations (should be > 0)")
	cmd.Flags().BoolVar(&all, "all", false, "destroy all talis instances across all providers and all experiments")

	return cmd
}

// resolveValue selects a value based on priority: flag > env > config
func resolveValue(flagVal, envKey, configVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if env := os.Getenv(envKey); env != "" {
		if configVal != "" {
			log.Printf("Using %s from environment variable instead of config", envKey)
		}
		return env
	}
	return configVal
}

// resolveSSHPubKeyPath selects the SSH public key path: flag > env > config.
func resolveSSHPubKeyPath(flagVal, configVal string) string {
	return resolveValue(flagVal, EnvVarPubSSHKeyPath, configVal)
}

func listCmd() *cobra.Command {
	var rootDir string
	var cfgPath string
	var DOAPIToken string
	var GCProject string
	var GCKeyJSONPath string
	var AWSRegion string

	cmd := &cobra.Command{
		Use:   "list",
		Short: "Lists the instances in the network",
		Long:  "Lists the instances in the network. Can be used to see if someone is running experiments at the moment",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := LoadConfigFile(filepath.Join(rootDir, cfgPath))
			if err != nil {
				return fmt.Errorf("failed to load config: %w", err)
			}

			// overwrite the config values if flags or env vars are set
			// flag > env > config
			cfg.DigitalOceanToken = resolveValue(DOAPIToken, EnvVarDigitalOceanToken, cfg.DigitalOceanToken)
			cfg.GoogleCloudProject = resolveValue(GCProject, EnvVarGoogleCloudProject, cfg.GoogleCloudProject)
			cfg.GoogleCloudKeyJSONPath = resolveValue(GCKeyJSONPath, EnvVarGoogleCloudKeyJSONPath, cfg.GoogleCloudKeyJSONPath)
			cfg.AWSRegion = resolveValue(AWSRegion, EnvVarAWSRegion, cfg.AWSRegion)

			client, err := NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create client: %w", err)
			}

			return client.List(cmd.Context())
		},
	}

	cmd.Flags().StringVarP(&rootDir, "directory", "d", ".", "root directory in which to initialize")
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "config.json", "name of the config")
	cmd.Flags().StringVarP(&DOAPIToken, "do-api-token", "t", "", "digital ocean api token (defaults to config or env)")
	cmd.Flags().StringVar(&GCProject, "gc-project", "", "google cloud project (defaults to config or env)")
	cmd.Flags().StringVar(&GCKeyJSONPath, "gc-key-json-path", "", "path to google cloud service account key JSON file (defaults to config or env)")
	cmd.Flags().StringVar(&AWSRegion, "aws-region", "", "AWS default region for EC2 (defaults to config or AWS_DEFAULT_REGION)")

	return cmd
}

func checkForRunningExperiments(ctx context.Context, cfg Config) error {
	var hasRunningExperiments bool

	if cfg.DigitalOceanToken != "" {
		tokenSource := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cfg.DigitalOceanToken})
		doClient := godo.NewClient(oauth2.NewClient(ctx, tokenSource))
		running, err := checkForRunningDOExperiments(ctx, doClient, cfg.Experiment, cfg.ChainID)
		if err != nil {
			log.Printf("⚠️  Warning: failed to check DigitalOcean for running experiments: %v", err)
		} else if running {
			hasRunningExperiments = true
			log.Printf("⚠️  Found experiment '%s' with chainID '%s' already running in DigitalOcean", cfg.Experiment, cfg.ChainID)
		}
	}

	if cfg.GoogleCloudProject != "" {
		opts, err := gcClientOptions(cfg)
		if err != nil {
			log.Printf("⚠️  Warning: failed to create Google Cloud client options: %v", err)
		} else {
			running, err := checkForRunningGCExperiments(ctx, cfg.GoogleCloudProject, opts, cfg.Experiment, cfg.ChainID)
			if err != nil {
				log.Printf("⚠️  Warning: failed to check Google Cloud for running experiments: %v", err)
			} else if running {
				hasRunningExperiments = true
				log.Printf("⚠️  Found experiment '%s' with chainID '%s' already running in Google Cloud", cfg.Experiment, cfg.ChainID)
			}
		}
	}

	if cfg.AWSRegion != "" {
		running, err := checkForRunningAWSExperiments(ctx, true, cfg.Experiment, cfg.ChainID)
		if err != nil {
			log.Printf("⚠️  Warning: failed to check AWS for running experiments: %v", err)
		} else if running {
			hasRunningExperiments = true
			log.Printf("⚠️  Found experiment '%s' with chainID '%s' already running in AWS", cfg.Experiment, cfg.ChainID)
		}
	}

	if hasRunningExperiments {
		return fmt.Errorf("experiment '%s' with chainID '%s' is already running", cfg.Experiment, cfg.ChainID)
	}

	return nil
}

func destroyAllInstances(ctx context.Context, cfg Config, workers int) error {
	var wg sync.WaitGroup
	// One slot per potential provider goroutine (DO + GCP + AWS). Sized
	// to match max writers so a three-way all-fail doesn't deadlock on
	// errCh<- (wg.Wait() below blocks on the goroutine, which blocks on
	// the channel send if capacity < writers).
	errCh := make(chan error, 3)

	if cfg.DigitalOceanToken != "" {
		wg.Go(func() {
			log.Println("Destroying all DigitalOcean instances...")
			tokenSource := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: cfg.DigitalOceanToken})
			doClient := godo.NewClient(oauth2.NewClient(ctx, tokenSource))
			if _, err := destroyAllTalisDroplets(ctx, doClient, workers); err != nil {
				errCh <- fmt.Errorf("DigitalOcean: %w", err)
			}
		})
	}

	if cfg.GoogleCloudProject != "" {
		wg.Go(func() {
			log.Println("Destroying all Google Cloud instances...")
			opts, err := gcClientOptions(cfg)
			if err != nil {
				errCh <- fmt.Errorf("google Cloud client options: %w", err)
				return
			}
			if _, err := destroyAllTalisGCInstances(ctx, cfg.GoogleCloudProject, opts, workers); err != nil {
				errCh <- fmt.Errorf("google Cloud: %w", err)
			}
		})
	}

	if cfg.AWSRegion != "" || os.Getenv(EnvVarAWSAccessKeyID) != "" {
		wg.Go(func() {
			log.Println("Destroying all AWS instances...")
			if _, err := destroyAllTalisAWSInstances(ctx, workers); err != nil {
				errCh <- fmt.Errorf("AWS: %w", err)
			}
		})
	}

	wg.Wait()
	close(errCh)

	errs := make([]error, 0, 3)
	for err := range errCh {
		errs = append(errs, err)
	}

	if len(errs) > 0 {
		var sb strings.Builder
		sb.WriteString("errors destroying instances:\n")
		for _, err := range errs {
			sb.WriteString("- " + err.Error() + "\n")
		}
		return errors.New(sb.String())
	}

	log.Println("✅ All talis instances destroyed")
	return nil
}
