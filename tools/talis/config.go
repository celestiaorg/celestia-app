package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

type NodeType string

const (
	// Validator represents a validator node in the network.
	Validator NodeType = "validator"
	// Bridge represents a bridge node in the network.
	Bridge NodeType = "bridge"
	// Light represents a light node in the network.
	Light NodeType = "light"
	// Observability represents a observability monitoring node for Prometheus/Grafana.
	Observability NodeType = "observability"
	// Encoder represents a dedicated fibre-txsim encoder node.
	Encoder NodeType = "encoder"
	// Reader represents a dedicated fibre-reader node.
	Reader NodeType = "reader"
)

var (
	valCount           = atomic.Uint32{}
	nodeCount          = atomic.Uint32{}
	lightCount         = atomic.Uint32{}
	observabilityCount = atomic.Uint32{}
	encoderCount       = atomic.Uint32{}
	readerCount        = atomic.Uint32{}
)

// NodeName returns the name of the node based on its type and index. The
// name is in the format "<node_type>-<index>". For example, "validator-0" or
// "bridge-1". Index is a global counter that is incremented for each node created.
func NodeName(nodeType NodeType) string {
	index := 0
	switch nodeType {
	case Validator:
		index = int(valCount.Add(1)) - 1
	case Bridge:
		index = int(nodeCount.Add(1)) - 1
	case Light:
		index = int(lightCount.Add(1)) - 1
	case Observability:
		index = int(observabilityCount.Add(1)) - 1
	case Encoder:
		index = int(encoderCount.Add(1)) - 1
	case Reader:
		index = int(readerCount.Add(1)) - 1
	default:
		panic(fmt.Sprintf("unknown node type: %s", nodeType))
	}
	return fmt.Sprintf("%s-%d", nodeType, index)
}

// Provider simply marks the provider the instance config should target.
type Provider string

const (
	DigitalOcean Provider = "digitalocean"
	GoogleCloud  Provider = "googlecloud"
	AWS          Provider = "aws"
)

// Instance represents a single instance in the network. It contains
// information about the instance such as its public and private IP address,
// provider, region, and name. It also contains a list of tags that are
// attached to the instance.
type Instance struct {
	NodeType NodeType `json:"node_type"`
	// PublicIP is the public IP address of the instance.
	PublicIP string `json:"public_ip"`
	// PrivateIP is the private IP address of the instance.
	PrivateIP string `json:"private_ip"`
	// Provider is the provider of the instance. For example, "digitalocean" or
	// "aws".
	Provider Provider `json:"provider"`
	// Slug is a provider specific string that determines what type of instance
	// the node is ran on.
	Slug string `json:"slug"`
	// Region is the region in which the instance is created. For example,
	// "nyc1" for DigitalOcean or "us-east-1" for AWS.
	Region string `json:"region"`
	// Zone is the provider-specific availability zone within Region. Empty
	// means "any zone". Currently only populated for AWS (e.g. "us-east-1a")
	// so instances can be pinned to a single AZ for free intra-AZ traffic
	// and minimum latency within a cluster placement group.
	Zone string `json:"zone,omitempty"`
	// Name is the name of the instance. This is used to identify the instance
	// in the network and is also used as the hostname of the instance. It
	// therefore should be unique.
	Name string `json:"name"`
	// Tags are attached to every spun up instance. They are used to identify
	// the instance in the network, associate the instance with an experiment
	// and network, and mark as a talis instance.
	Tags []string `json:"tags"`
}

func NewBaseInstance(nodeType NodeType) Instance {
	name := NodeName(nodeType)
	return Instance{
		NodeType:  nodeType,
		PublicIP:  "TBD",
		PrivateIP: "TBD",
		Name:      name,
		Tags:      []string{"talis"},
	}
}

func (i Instance) WithExperiment(experimentID, chainID string) Instance {
	index := extractIndexFromName(i.Name)
	experimentTag := ExperimentTag(i.NodeType, index, experimentID, chainID)
	i.Tags = append(i.Tags, experimentTag)
	return i
}

func extractIndexFromName(name string) int {
	parts := strings.Split(name, "-")
	if len(parts) < 2 {
		return 0
	}
	index, _ := strconv.Atoi(parts[len(parts)-1])
	return index
}

func ExperimentTag(nodeType NodeType, index int, experimentID, chainID string) string {
	return fmt.Sprintf("%s-%d-%s-%s", nodeType, index, experimentID, chainID)
}

func GetExperimentTag(tags []string) string {
	for _, tag := range tags {
		if strings.HasPrefix(tag, "validator-") || strings.HasPrefix(tag, "bridge-") || strings.HasPrefix(tag, "light-") || strings.HasPrefix(tag, "observability-") || strings.HasPrefix(tag, "encoder-") || strings.HasPrefix(tag, "reader-") {
			return tag
		}
	}
	return ""
}

// Config describes the desired state of the network.
type Config struct {
	Validators    []Instance `json:"validators"`
	Bridges       []Instance `json:"bridges,omitempty"`
	Lights        []Instance `json:"lights,omitempty"`
	Observability []Instance `json:"observability,omitempty"`
	Encoders      []Instance `json:"encoders,omitempty"`
	Readers       []Instance `json:"readers,omitempty"`

	// ChainID is the chain ID of the network. This is used to identify the
	// network and is also used as the chain ID of the network. It is
	// automatically prefixed with "talis-" by default. This is required to
	// increase the square size beyond the v4 limit of 128.
	ChainID string `json:"chain_id"`
	// Experiment is the experiment ID of the network. This is used to index which experiment
	// the network is associated with.
	Experiment string `json:"experiment"`
	// SSHPubKeyPath is the path to the SSH public key that will be added to
	// every instance.
	SSHPubKeyPath string `json:"ssh_pub_key_path"`
	// SSHKeyName is the name of the SSH key that will be used to access the
	// instances. This is used to identify the SSH key in the provider's
	// dashboard. If it's not already kept by the provider, the key will be
	// added.
	SSHKeyName string `json:"ssh_key_name"`
	// DigitalOceanToken is used to authenticate with DigitalOcean. It can be
	// provided via an env var or flag.
	DigitalOceanToken      string `json:"digitalocean_token"`
	GoogleCloudProject     string `json:"google_cloud_project"`
	GoogleCloudKeyJSONPath string `json:"google_cloud_key_json_path"`
	// AWSRegion is the default region for launching EC2 instances. When set
	// (and DigitalOceanToken / GoogleCloudProject are empty), NewClient
	// uses AWS as the compute provider. Credentials come from the standard
	// AWS SDK credential chain (env vars, ~/.aws/credentials, IAM role).
	AWSRegion string `json:"aws_region"`
	// AWSZone is the availability zone within AWSRegion. All AWS instances
	// get pinned to this AZ + a cluster placement group so intra-cluster
	// traffic stays free and latency is minimised. Empty means "default AZ".
	AWSZone  string   `json:"aws_zone"`
	S3Config S3Config `json:"s3_config"`
}

// NewConfig builds a fresh talis config. The provider determines which
// env vars populate the S3 payload bucket: AWS reads AWS_*, DigitalOcean
// and GoogleCloud read DO_SPACES_*. Any other value yields a zero
// S3Config — populate it yourself via WithS3Config.
func NewConfig(experiment, chainID string, provider Provider) Config {
	return Config{
		Validators:    []Instance{},
		Bridges:       []Instance{},
		Lights:        []Instance{},
		Observability: []Instance{},
		Encoders:      []Instance{},
		Readers:       []Instance{},
		Experiment:    experiment,
		ChainID:       TalisChainID(chainID),
		S3Config:      s3ConfigFromEnv(provider),
	}
}

// s3ConfigFromEnv returns the S3 payload-bucket config for the given
// compute provider. Each provider pulls from its own, non-overlapping
// env var prefix so AWS and DigitalOcean Spaces setups never stomp on
// each other. Unknown providers return a zero S3Config so callers can
// populate it explicitly via WithS3Config.
func s3ConfigFromEnv(provider Provider) S3Config {
	switch provider {
	case AWS:
		return S3Config{
			AccessKeyID:     os.Getenv(EnvVarAWSAccessKeyID),
			SecretAccessKey: os.Getenv(EnvVarAWSSecretAccessKey),
			BucketName:      os.Getenv(EnvVarAWSS3Bucket),
			Region:          os.Getenv(EnvVarAWSRegion),
			// Endpoint intentionally empty → real AWS S3.
		}
	case DigitalOcean, GoogleCloud:
		return S3Config{
			AccessKeyID:     os.Getenv(EnvVarDOSpacesAccessKeyID),
			SecretAccessKey: os.Getenv(EnvVarDOSpacesSecretAccessKey),
			BucketName:      os.Getenv(EnvVarDOSpacesBucket),
			Region:          os.Getenv(EnvVarDOSpacesRegion),
			Endpoint:        os.Getenv(EnvVarDOSpacesEndpoint),
		}
	default:
		return S3Config{}
	}
}

func (cfg Config) WithSSHPubKeyPath(path string) Config {
	cfg.SSHPubKeyPath = path
	return cfg
}

func (cfg Config) WithSSHKeyName(name string) Config {
	cfg.SSHKeyName = name
	return cfg
}

func (cfg Config) WithDigitalOceanToken(token string) Config {
	cfg.DigitalOceanToken = token
	return cfg
}

func (cfg Config) WithGoogleCloudProject(project string) Config {
	cfg.GoogleCloudProject = project
	return cfg
}

func (cfg Config) WithGoogleCloudKeyJSONPath(keyJSONPath string) Config {
	cfg.GoogleCloudKeyJSONPath = keyJSONPath
	return cfg
}

func (cfg Config) WithAWSRegion(region string) Config {
	cfg.AWSRegion = region
	return cfg
}

func (cfg Config) WithAWSZone(zone string) Config {
	cfg.AWSZone = zone
	return cfg
}

func (cfg Config) WithS3Config(s3 S3Config) Config {
	cfg.S3Config = s3
	return cfg
}

func (cfg Config) WithDigitalOceanValidator(region string) Config {
	i := NewDigitalOceanValidator(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Validators = append(cfg.Validators, i)
	return cfg
}

func (cfg Config) WithDigitalOceanObservability(region string) Config {
	i := NewDigitalOceanObservability(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Observability = append(cfg.Observability, i)
	return cfg
}

func (cfg Config) WithGoogleCloudValidator(region string) Config {
	i := NewGoogleCloudValidator(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Validators = append(cfg.Validators, i)
	return cfg
}

func (cfg Config) WithGoogleCloudObservability(region string) Config {
	i := NewGoogleCloudObservability(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Observability = append(cfg.Observability, i)
	return cfg
}

func (cfg Config) WithDigitalOceanEncoder(region string) Config {
	i := NewDigitalOceanEncoder(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Encoders = append(cfg.Encoders, i)
	return cfg
}

func (cfg Config) WithGoogleCloudEncoder(region string) Config {
	i := NewGoogleCloudEncoder(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Encoders = append(cfg.Encoders, i)
	return cfg
}

func (cfg Config) WithAWSValidator(region string) Config {
	i := NewAWSValidator(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Validators = append(cfg.Validators, i)
	return cfg
}

func (cfg Config) WithAWSObservability(region string) Config {
	i := NewAWSObservability(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Observability = append(cfg.Observability, i)
	return cfg
}

func (cfg Config) WithAWSEncoder(region string) Config {
	i := NewAWSEncoder(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Encoders = append(cfg.Encoders, i)
	return cfg
}

func (cfg Config) WithDigitalOceanReader(region string) Config {
	i := NewDigitalOceanReader(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Readers = append(cfg.Readers, i)
	return cfg
}

func (cfg Config) WithGoogleCloudReader(region string) Config {
	i := NewGoogleCloudReader(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Readers = append(cfg.Readers, i)
	return cfg
}

func (cfg Config) WithAWSReader(region string) Config {
	i := NewAWSReader(region).WithExperiment(cfg.Experiment, cfg.ChainID)
	cfg.Readers = append(cfg.Readers, i)
	return cfg
}

func (cfg Config) WithChainID(chainID string) Config {
	cfg.ChainID = TalisChainID(chainID)
	return cfg
}

func (cfg Config) Save(root string) error {
	return cfg.SaveFile(filepath.Join(root, "config.json"))
}

// SaveFile writes the config to the given file path.
func (cfg Config) SaveFile(configFilePath string) (err error) {
	// Create the directory if it doesn't exist
	if err := os.MkdirAll(filepath.Dir(configFilePath), 0o755); err != nil {
		return err
	}

	cfgFile, err := os.OpenFile(configFilePath, os.O_RDWR|os.O_CREATE|os.O_SYNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := cfgFile.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to close config file: %w", closeErr))
		}
	}()

	// The config can hold credentials. The mode above does not apply to an
	// existing file.
	if err := cfgFile.Chmod(0o600); err != nil {
		return err
	}

	// Write the config to the file
	encoder := json.NewEncoder(cfgFile)
	encoder.SetIndent("", "  ")
	return encoder.Encode(cfg)
}

// LoadConfig loads config.json from the specified directory.
func LoadConfig(rootDir string) (Config, error) {
	return LoadConfigFile(filepath.Join(rootDir, "config.json"))
}

// LoadConfigFile loads the config from the given file path.
func LoadConfigFile(path string) (Config, error) {
	cfgFile, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer cfgFile.Close()

	var cfg Config
	decoder := json.NewDecoder(cfgFile)
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func TalisChainID(chainID string) string {
	return "talis-" + chainID
}

func (cfg Config) UpdateInstance(name, publicIP, privateIP string) (Config, error) {
	for i := range cfg.Validators {
		if cfg.Validators[i].Name == name {
			cfg.Validators[i].PublicIP = publicIP
			cfg.Validators[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	for i := range cfg.Bridges {
		if cfg.Bridges[i].Name == name {
			cfg.Bridges[i].PublicIP = publicIP
			cfg.Bridges[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	for i := range cfg.Lights {
		if cfg.Lights[i].Name == name {
			cfg.Lights[i].PublicIP = publicIP
			cfg.Lights[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	for i := range cfg.Observability {
		if cfg.Observability[i].Name == name {
			cfg.Observability[i].PublicIP = publicIP
			cfg.Observability[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	for i := range cfg.Encoders {
		if cfg.Encoders[i].Name == name {
			cfg.Encoders[i].PublicIP = publicIP
			cfg.Encoders[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	for i := range cfg.Readers {
		if cfg.Readers[i].Name == name {
			cfg.Readers[i].PublicIP = publicIP
			cfg.Readers[i].PrivateIP = privateIP
			return cfg, nil
		}
	}
	return cfg, fmt.Errorf("instance %s not found", name)
}
