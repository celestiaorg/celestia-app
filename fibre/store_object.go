package fibre

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/celestiaorg/celestia-app/v13/x/fibre/types"
)

const maxObjectDeleteBatchSize = 1000

// objectReadBufferSize caps the read buffer of each shard object GET.
const objectReadBufferSize = 1 << 20

// Direct backend reads without a marker keep the full buffer.
func objectReadBuffer(size int64) int64 {
	if size <= 0 {
		return objectReadBufferSize
	}
	return min(size, objectReadBufferSize)
}

type s3ObjectClient interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	DeleteObjects(context.Context, *s3.DeleteObjectsInput, ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error)
}

type shardID struct {
	commitment  Commitment
	promiseHash []byte
}

// objectBackend stores shard payloads in S3-compatible object storage.
type objectBackend struct {
	client         s3ObjectClient
	namespace      objectNamespace
	metrics        *serverMetrics
	requestTimeout time.Duration
	gets           chan struct{} // one slot per GET in flight, up to maxObjectGets
}

var _ shardBackend = (*objectBackend)(nil)

func (*objectBackend) backendTag() shardBackendTag {
	return objectBackendTag
}

func newObjectBackend(client s3ObjectClient, namespace objectNamespace) *objectBackend {
	return &objectBackend{client: client, namespace: namespace.canonical(), requestTimeout: defaultObjectRequestTimeout, gets: make(chan struct{}, maxObjectGets)}
}

func (b *objectBackend) Put(ctx context.Context, commitment Commitment, promiseHash []byte, shard *types.BlobShard) error {
	ctx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	reader, err := newShardReader(shard)
	if err != nil {
		return fmt.Errorf("encoding shard object: %w", err)
	}

	_, putErr := b.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(b.namespace.Bucket),
		Key:           aws.String(b.objectKey(commitment, promiseHash)),
		Body:          reader,
		ContentLength: aws.Int64(reader.size),
		IfNoneMatch:   aws.String("*"),
	}, objectPutOptions)

	if hasObjectErrorCode(putErr, "PreconditionFailed") {
		// IfNoneMatch: "*" rejected this upload because a shard already exists for this commitment and promise hash.
		return nil
	}
	if putErr != nil {
		return fmt.Errorf("putting shard object: %w", putErr)
	}
	return nil
}

func objectPutOptions(options *s3.Options) {
	options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	// Avoid hashing the full shard for SigV4 signing.
	options.APIOptions = append(options.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
}

func (b *objectBackend) Get(ctx context.Context, commitment Commitment, promiseHash []byte) (*types.BlobShard, error) {
	return b.getShard(ctx, b.objectKey(commitment, promiseHash), nil, 0)
}

// getShard reads the shard stored at key, or in byte range rng of it when set.
func (b *objectBackend) getShard(ctx context.Context, key string, rng *string, size int64) (_ *types.BlobShard, err error) {
	ctx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	start := time.Now()
	select {
	case b.gets <- struct{}{}:
		defer func() { <-b.gets }()
		if b.metrics != nil {
			b.metrics.backendGetSlotWait.Record(ctx, time.Since(start).Seconds())
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	done := b.metrics.observeBackendGet(ctx, storageBackendObject)
	defer func() { done(err) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	output, err := b.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(b.namespace.Bucket),
		Key:    aws.String(key),
		Range:  rng,
	})
	if isObjectNotFound(err) {
		return nil, ErrStoreNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("getting shard object: %w", err)
	}
	defer output.Body.Close()

	reader := bufio.NewReaderSize(b.metrics.backendReader(ctx, storageBackendObject, output.Body), int(objectReadBuffer(size)))
	shard, err := readShardBinary(reader)
	if err != nil {
		return nil, fmt.Errorf("decoding shard object: %w", err)
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("reading shard object: %w", err)
		}
		return nil, errors.New("unexpected trailing data in shard object")
	}
	return shard, nil
}

func (b *objectBackend) Has(ctx context.Context, commitment Commitment, promiseHash []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return false, err
	}

	_, err := b.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(b.namespace.Bucket),
		Key:    aws.String(b.objectKey(commitment, promiseHash)),
	})
	switch {
	case isObjectNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("checking shard object: %w", err)
	default:
		return true, nil
	}
}

func (b *objectBackend) Delete(ctx context.Context, commitment Commitment, promiseHash []byte) error {
	ctx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}

	_, err := b.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(b.namespace.Bucket),
		Key:    aws.String(b.objectKey(commitment, promiseHash)),
	})
	if isObjectNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("deleting shard object: %w", err)
	}
	return nil
}

// DeleteObjects deletes up to 1,000 objects. Returned errors align with ids.
func (b *objectBackend) DeleteObjects(ctx context.Context, ids []shardID) ([]error, error) {
	ctx, cancel := context.WithTimeout(ctx, b.requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ids) > maxObjectDeleteBatchSize {
		return nil, fmt.Errorf("object delete batch has %d entries, maximum is %d", len(ids), maxObjectDeleteBatchSize)
	}
	if len(ids) == 0 {
		return []error{}, nil
	}

	objects := make([]s3types.ObjectIdentifier, len(ids))
	// S3 returns failures by key; map each key back to its input positions.
	// Keep every position so duplicate IDs receive the same error.
	indices := make(map[string][]int, len(ids))
	for i, id := range ids {
		key := b.objectKey(id.commitment, id.promiseHash)
		objects[i].Key = aws.String(key)
		indices[key] = append(indices[key], i)
	}

	output, err := b.client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(b.namespace.Bucket),
		Delete: &s3types.Delete{
			Objects: objects,
			Quiet:   aws.Bool(true),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("deleting shard objects: %w", err)
	}

	result := make([]error, len(ids))
	for _, objectErr := range output.Errors {
		if objectErr.Key == nil {
			return nil, errors.New("object delete response contains an error without a key")
		}
		key := *objectErr.Key
		keyIndices, ok := indices[key]
		if !ok {
			return nil, fmt.Errorf("object delete response contains unknown key %q", key)
		}
		code := aws.ToString(objectErr.Code)
		if code == "NoSuchKey" || code == "NotFound" {
			continue
		}
		deleteErr := fmt.Errorf("deleting object %q: %s: %s", key, code, aws.ToString(objectErr.Message))
		for _, i := range keyIndices {
			result[i] = deleteErr
		}
	}
	return result, nil
}

func (b *objectBackend) objectKey(commitment Commitment, promiseHash []byte) string {
	return b.key(shardsSubdir, commitment.String()+"-"+hex.EncodeToString(promiseHash))
}

func (b *objectBackend) key(subdir, name string) string {
	return path.Join(b.namespace.Prefix, b.namespace.ChainID, b.namespace.ValidatorAddress, subdir, name)
}

func isObjectNotFound(err error) bool {
	return hasObjectErrorCode(err, "NoSuchKey") || hasObjectErrorCode(err, "NotFound")
}

// hasObjectErrorCode unwraps AWS SDK service errors and matches their API code.
func hasObjectErrorCode(err error, code string) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}
