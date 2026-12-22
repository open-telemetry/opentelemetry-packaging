// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ErrPrecondition indicates that an object no longer matches the state a run
// read, or that a conditional package upload found an existing object.
var ErrPrecondition = errors.New("object precondition failed")

// PutOptions makes every write conditional. SHA256 is stored as user metadata
// on packages, independently of S3's native checksum support. CacheControl is
// stored on the object and served to clients and CDN caches.
type PutOptions struct {
	IfMatch      string
	IfAbsent     bool
	SHA256       string
	ContentType  string
	CacheControl string
}

// PackageInfo is the information needed to resolve an interrupted package put.
type PackageInfo struct {
	Size   int64
	SHA256 string
}

// Store exposes only the operations used by publishing. Deletion is restricted
// to snapshot keys; packages and repository metadata are never deleted.
type Store interface {
	ObjectReader
	Put(context.Context, string, io.ReadSeeker, PutOptions) error
	Head(context.Context, string) (PackageInfo, error)
	ListSnapshots(context.Context) ([]string, error)
	DeleteSnapshot(context.Context, string) error
}

// S3Store is the authenticated R2 adapter. It uses single-part PutObject calls.
type S3Store struct {
	client *s3.Client
	bucket string
}

// S3StoreConfig supplies an account endpoint, bucket, and explicit credentials.
type S3StoreConfig struct {
	Endpoint        string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
}

// NewS3Store uses explicit credentials and never falls back to a machine's AWS
// credential chain. Endpoint is an account endpoint, without a bucket path.
func NewS3Store(config S3StoreConfig) (*S3Store, error) {
	u, err := parseHTTPURL(config.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("R2_ENDPOINT: %w", err)
	}
	if strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("R2_ENDPOINT must be an HTTP(S) account endpoint without a bucket path")
	}
	if config.Bucket == "" ||
		strings.ContainsAny(config.Bucket, "/\\\r\n") ||
		config.AccessKeyID == "" ||
		config.SecretAccessKey == "" {
		return nil, errors.New("R2 bucket and both credentials are required")
	}
	client := s3.NewFromConfig(aws.Config{
		Region:                     "auto",
		Credentials:                credentials.NewStaticCredentialsProvider(config.AccessKeyID, config.SecretAccessKey, ""),
		HTTPClient:                 &http.Client{Timeout: 15 * time.Minute},
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}, func(options *s3.Options) {
		options.BaseEndpoint = new(strings.TrimRight(config.Endpoint, "/"))
		options.UsePathStyle = true
	})
	return &S3Store{
		client: client,
		bucket: config.Bucket,
	}, nil
}

func (s *S3Store) Get(ctx context.Context, key string) (Object, error) {
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return Object{}, storeError("get", key, err)
	}
	defer result.Body.Close()
	data, err := readMetadata(result.Body)
	if err != nil {
		return Object{}, fmt.Errorf("reading bucket metadata %s: %w", key, err)
	}
	return Object{Data: data, ETag: aws.ToString(result.ETag)}, nil
}

func (s *S3Store) Put(ctx context.Context, key string, body io.ReadSeeker, options PutOptions) error {
	if options.IfAbsent == (options.IfMatch != "") {
		return errors.New("a put requires exactly one of IfMatch and IfAbsent")
	}
	input := &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: body}
	if options.IfAbsent {
		input.IfNoneMatch = new("*")
	} else {
		input.IfMatch = &options.IfMatch
	}
	if options.ContentType != "" {
		input.ContentType = &options.ContentType
	}
	if options.CacheControl != "" {
		input.CacheControl = &options.CacheControl
	}
	if options.SHA256 != "" {
		input.Metadata = map[string]string{"sha256": options.SHA256}
	}
	_, err := s.client.PutObject(ctx, input)
	return storeError("put", key, err)
}

func (s *S3Store) Head(ctx context.Context, key string) (PackageInfo, error) {
	result, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return PackageInfo{}, storeError("head", key, err)
	}
	return PackageInfo{Size: aws.ToInt64(result.ContentLength), SHA256: result.Metadata["sha256"]}, nil
}

func (s *S3Store) ListSnapshots(ctx context.Context) ([]string, error) {
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: new(snapshotsPrefix)})
	var keys []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, storeError("list", snapshotsPrefix, err)
		}
		for _, object := range page.Contents {
			keys = append(keys, aws.ToString(object.Key))
		}
	}
	return keys, nil
}

func (s *S3Store) DeleteSnapshot(ctx context.Context, key string) error {
	if !strings.HasPrefix(key, snapshotsPrefix) || validPath(key) != nil {
		return fmt.Errorf("refusing to delete non-snapshot key %q", key)
	}
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	return storeError("delete snapshot", key, err)
}

// Avoid including request URLs or credentials from SDK transport errors. The
// API code and object key identify the failure without exposing the endpoint.
func storeError(operation, key string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	code := "request failed"
	if api, ok := errors.AsType[smithy.APIError](err); ok {
		code = api.ErrorCode()
	}
	if response, ok := errors.AsType[*smithyhttp.ResponseError](err); ok {
		switch {
		// A missing bucket is also a 404, and must not look like an empty one.
		case response.HTTPStatusCode() == 404 && code != "NoSuchBucket":
			return fmt.Errorf("%s %s: %w", operation, key, ErrObjectNotFound)
		case response.HTTPStatusCode() == 412:
			return fmt.Errorf("%s %s: %w", operation, key, ErrPrecondition)
		}
	}
	return fmt.Errorf("R2 %s %s: %s", operation, key, code)
}
