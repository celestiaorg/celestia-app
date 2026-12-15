package fibre

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	pebbledb "github.com/cockroachdb/pebble/v2"
)

const defaultObjectRequestTimeout = 30 * time.Second

const (
	// maxIdleObjectConns is the idle connection pool to object storage.
	maxIdleObjectConns = 512
	// maxObjectGets caps concurrent shard GETs, so a flood of small downloads
	// waits for a slot instead of opening unbounded sockets. It matches the idle
	// pool, so the GETs it admits can reuse pooled connections. Uploads are not
	// gated by it.
	maxObjectGets = maxIdleObjectConns
	// objectConnBufferSize is the read and the write buffer of each connection
	// to object storage.
	objectConnBufferSize = 256 << 10
	// objectConnMemory bounds the memory of one connection to object storage:
	// its read and write buffers plus an allowance for TLS record buffers.
	objectConnMemory = 2*objectConnBufferSize + 64<<10
)

const (
	// defaultShardsPerObject keeps one shard per S3 object, which is the plain
	// object path with no packing.
	defaultShardsPerObject = 1
	// maxShardsPerObject bounds how many shards one packed object may hold.
	maxShardsPerObject = 1024
)

type objectStorageCredentialsError struct {
	cause error
}

func (e *objectStorageCredentialsError) Error() string {
	return fmt.Sprintf("loading object storage credentials: %v", e.cause)
}

func (e *objectStorageCredentialsError) Unwrap() error {
	return e.cause
}

// ObjectStorageConfig configures S3-compatible storage. Credentials use the AWS SDK credential chain.
type ObjectStorageConfig struct {
	// ChainID and ValidatorAddress are derived by the server at startup.
	objectNamespace
	Region string `toml:"region" comment:"Use auto for Cloudflare R2."`
	// RequestTimeout bounds an object operation, including retries and response reads.
	RequestTimeout time.Duration `toml:"request_timeout" comment:"Timeout per object operation in nanoseconds. Zero uses 30 seconds."`
	// ShardsPerObject batches several shards into one S3 PUT; 1 disables packing.
	ShardsPerObject int `toml:"shards_per_object" comment:"Shards packed into one S3 object. Default 1 writes one object per shard. See \"Packing shards into one S3 object\" in fibre/README.md before raising it."`
	// OverrideNamespace accepts a namespace change after operator migration.
	OverrideNamespace bool `toml:"-"`
}

// Validate removes surrounding whitespace and checks the settings required to access object storage.
func (cfg *ObjectStorageConfig) Validate() error {
	cfg.Region = strings.TrimSpace(cfg.Region)
	cfg.Bucket = strings.TrimSpace(cfg.Bucket)
	cfg.Prefix = strings.TrimSpace(cfg.Prefix)
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("object_storage.endpoint must be an absolute HTTPS URL without credentials, query, or fragment")
	}
	if cfg.Region == "" {
		return fmt.Errorf("object_storage.region is required")
	}
	if cfg.Bucket == "" {
		return fmt.Errorf("object_storage.bucket is required")
	}
	if strings.Trim(cfg.Prefix, "/") == "" {
		return fmt.Errorf("object_storage.prefix is required")
	}
	if prefix := cfg.canonical().Prefix; prefix != strings.TrimSpace(prefix) {
		return fmt.Errorf("object_storage.prefix must not start or end with whitespace after path cleaning")
	}
	if cfg.RequestTimeout < 0 {
		return fmt.Errorf("object_storage.request_timeout must not be negative")
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = defaultObjectRequestTimeout
	}
	if cfg.ShardsPerObject < 0 || cfg.ShardsPerObject > maxShardsPerObject {
		return fmt.Errorf("object_storage.shards_per_object must be between 1 and %d", maxShardsPerObject)
	}
	if cfg.ShardsPerObject == 0 {
		cfg.ShardsPerObject = defaultShardsPerObject
	}
	return nil
}

// validated returns a normalized copy when all object storage settings are structurally valid.
func (cfg ObjectStorageConfig) validated() (ObjectStorageConfig, bool) {
	if err := cfg.Validate(); err != nil {
		return ObjectStorageConfig{}, false
	}
	return cfg, true
}

func (cfg ObjectStorageConfig) endpointHost() string {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return ""
	}
	return endpoint.Hostname()
}

// openObjectBackend opens the backend for object mode or existing object markers.
// Local mode still needs it to read and prune shards written before a mode change.
// It also reports whether plain and packed object markers exist.
func openObjectBackend(ctx context.Context, cfg StoreConfig, db *pebbledb.DB) (_ shardBackend, hasObjects, hasPacked bool, _ error) {
	hasObjects, hasPacked, err := hasObjectMarkers(ctx, db)
	if err != nil {
		return nil, false, false, err
	}
	// Packed shards also live in object storage, so their markers require the
	// backend to be attached for reads and pruning even after a switch to
	// local mode, exactly like plain object markers.
	hasStored := hasObjects || hasPacked
	saved, recorded, err := readObjectNamespace(db)
	if err != nil {
		return nil, false, false, err
	}
	if hasStored && !recorded {
		return nil, false, false, fmt.Errorf("%w: object markers exist without an object namespace", ErrStoreIntegrity)
	}
	if !hasStored && cfg.StorageBackend != storageBackendObject {
		return nil, false, false, nil
	}
	cfg.Log.Warn("Changing storage_backend only affects new shards. Keep object storage configured and accessible until all object shards are pruned.",
		"storage_backend", cfg.StorageBackend)
	if err := cfg.ObjectStorage.Validate(); err != nil {
		return nil, false, false, fmt.Errorf("object storage must remain configured until all object shards are pruned: %w", err)
	}
	if cfg.ObjectStorage.ChainID == "" || cfg.ObjectStorage.ValidatorAddress == "" {
		return nil, false, false, fmt.Errorf("chain ID and validator address are required for object storage")
	}
	namespace := cfg.ObjectStorage.canonical()
	mismatch := hasStored && saved != namespace
	if mismatch {
		cfg.Log.Warn("Object storage namespace changed", "old", saved, "new", namespace,
			"override", cfg.ObjectStorage.OverrideNamespace)
		if !cfg.ObjectStorage.OverrideNamespace {
			return nil, false, false, fmt.Errorf("%w: object namespace mismatch; restore the previous configuration or migrate objects before using --override-object-namespace", ErrStoreIntegrity)
		}
	}
	client, err := dialObjectClient(ctx, cfg.ObjectStorage)
	if err != nil {
		return nil, false, false, err
	}
	if !recorded || saved != namespace {
		if err := saveObjectNamespace(db, namespace); err != nil {
			return nil, false, false, err
		}
	}
	backend := newObjectBackend(client, namespace)
	backend.requestTimeout = cfg.ObjectStorage.RequestTimeout
	return backend, hasObjects, hasPacked, nil
}

// dialObjectClient opens the object storage client. Tests replace it with an
// in-memory store.
var dialObjectClient = func(ctx context.Context, cfg ObjectStorageConfig) (s3ObjectClient, error) {
	client, err := newObjectClient(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func newObjectClient(ctx context.Context, cfg ObjectStorageConfig) (*s3.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, _, err := newS3Client(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if _, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(cfg.Bucket)}); err != nil {
		return nil, fmt.Errorf("checking object storage bucket %q: %w", cfg.Bucket, err)
	}
	return client, nil
}

func newS3Client(ctx context.Context, cfg ObjectStorageConfig) (*s3.Client, aws.Credentials, error) {
	httpClient := awshttp.NewBuildableClient().WithTransportOptions(func(tr *http.Transport) {
		tr.ForceAttemptHTTP2 = false
		tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
		tr.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(512)
		tr.MaxIdleConns, tr.MaxIdleConnsPerHost = maxIdleObjectConns, maxIdleObjectConns
		tr.IdleConnTimeout = 15 * time.Second
		tr.ResponseHeaderTimeout = cfg.RequestTimeout
		tr.WriteBufferSize, tr.ReadBufferSize = objectConnBufferSize, objectConnBufferSize
	})
	awsConfig, err := config.LoadDefaultConfig(ctx, config.WithRegion(cfg.Region), config.WithHTTPClient(httpClient))
	if err != nil {
		return nil, aws.Credentials{}, fmt.Errorf("loading AWS configuration: %w", err)
	}
	// The SDK resolves credentials lazily; fail startup if none can be retrieved.
	credentials, err := awsConfig.Credentials.Retrieve(ctx)
	if err != nil {
		return nil, aws.Credentials{}, &objectStorageCredentialsError{cause: err}
	}
	client := s3.NewFromConfig(awsConfig, func(options *s3.Options) {
		options.BaseEndpoint = aws.String(cfg.Endpoint)
	})
	return client, credentials, nil
}

// hasObjectMarkers reports whether plain and packed object markers exist. It
// reads no payloads and stops once it has seen both.
func hasObjectMarkers(ctx context.Context, db *pebbledb.DB) (hasObjects, hasPacked bool, _ error) {
	prefix := []byte(shardKeyPrefix)
	iter, err := db.NewIter(&pebbledb.IterOptions{
		LowerBound: prefix,
		UpperBound: prefixUpperBound(prefix),
	})
	if err != nil {
		return false, false, fmt.Errorf("creating shard iterator: %w", err)
	}
	defer iter.Close()

	for valid := iter.First(); valid && (!hasObjects || !hasPacked); valid = iter.Next() {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		backend, _, err := decodeShardMarkerBackend(iter.Value())
		if err != nil {
			continue
		}
		hasObjects = hasObjects || backend == objectBackendTag
		hasPacked = hasPacked || backend == packedObjectBackendTag
	}
	return hasObjects, hasPacked, iter.Error()
}
