// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func s3StoreForTest(t *testing.T, observe func(*http.Request)) (*S3Store, *s3mem.Backend) {
	t.Helper()
	backend := s3mem.New()
	require.NoError(t, backend.CreateBucket("test-bucket"))
	handler := gofakes3.New(backend).Server()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if observe != nil {
			observe(r)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	store, err := NewS3Store(S3StoreConfig{
		Endpoint:        server.URL,
		Bucket:          "test-bucket",
		AccessKeyID:     "test-access-key",
		SecretAccessKey: "test-secret-key",
	})
	require.NoError(t, err)
	return store, backend
}

// TestS3StoreProtocol checks real SDK requests for R2 signing, stored hashes, pagination, and snapshot-only deletion.
// gofakes3 supplies S3 behavior; the observer checks our R2 client configuration.
func TestS3StoreProtocol(t *testing.T) {
	var listCalls atomic.Int32
	store, backend := s3StoreForTest(t, func(r *http.Request) {
		assert.Contains(t, r.Header.Get("Authorization"), "/auto/s3/aws4_request")
		assert.Empty(t, r.Header.Get("Cache-Control"))
		assert.Empty(t, r.Header.Get("X-Amz-Sdk-Checksum-Algorithm"))
		assert.Empty(t, r.Header.Get("X-Amz-Checksum-Sha256"))
		assert.True(t, r.URL.Path == "/test-bucket" || strings.HasPrefix(r.URL.Path, "/test-bucket/"), r.URL.Path)
		if r.URL.Query().Get("list-type") != "" {
			assert.Equal(t, "_snapshots/", r.URL.Query().Get("prefix"))
			listCalls.Add(1)
		}
		if r.Method == http.MethodPut {
			assert.Equal(t, "*", r.Header.Get("If-None-Match"))
			assert.Equal(t, "application/x-rpm", r.Header.Get("Content-Type"))
		}
	})
	const packageKey = "rpm/x86_64/package.rpm"
	require.NoError(t, store.Put(t.Context(), packageKey, strings.NewReader("package"), PutOptions{
		IfAbsent:    true,
		SHA256:      "indexed-sha256",
		ContentType: "application/x-rpm",
	}))
	info, err := store.Head(t.Context(), packageKey)
	require.NoError(t, err)
	require.Equal(t, PackageInfo{Size: 7, SHA256: "indexed-sha256"}, info)
	object, err := store.Get(t.Context(), packageKey)
	require.NoError(t, err)
	require.Equal(t, []byte("package"), object.Data)
	require.NotEmpty(t, object.ETag)

	// Seed more than S3's default page size without making 1001 HTTP uploads.
	for i := range 1001 {
		_, err := backend.PutObject("test-bucket", fmt.Sprintf("_snapshots/%04d", i), nil, strings.NewReader("backup"), 6, nil)
		require.NoError(t, err)
	}
	keys, err := store.ListSnapshots(t.Context())
	require.NoError(t, err)
	require.Len(t, keys, 1001)
	require.Contains(t, keys, "_snapshots/0000")
	require.Contains(t, keys, "_snapshots/1000")
	require.Equal(t, int32(2), listCalls.Load())
	require.NoError(t, store.DeleteSnapshot(t.Context(), "_snapshots/0000"))
	_, err = store.Get(t.Context(), "_snapshots/0000")
	require.ErrorIs(t, err, ErrObjectNotFound)
	require.Error(t, store.DeleteSnapshot(t.Context(), packageKey))
	require.Error(t, store.DeleteSnapshot(t.Context(), "_snapshots/../rpm/repomd.xml"))
}

// TestS3ConditionalMetadataAndErrors checks guarded writes, unchanged objects after conflicts, missing objects, and invalid put conditions.
func TestS3ConditionalMetadataAndErrors(t *testing.T) {
	tests := []struct {
		name     string
		options  func(string) PutOptions
		wantErr  error
		wantBody string
	}{
		{
			name: "matching ETag",
			options: func(etag string) PutOptions {
				return PutOptions{IfMatch: etag}
			},
			wantBody: "updated",
		},
		{
			name: "stale ETag",
			options: func(string) PutOptions {
				return PutOptions{IfMatch: `"stale-etag"`}
			},
			wantErr:  ErrPrecondition,
			wantBody: "original",
		},
		{
			name: "existing object",
			options: func(string) PutOptions {
				return PutOptions{IfAbsent: true}
			},
			wantErr:  ErrPrecondition,
			wantBody: "original",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, _ := s3StoreForTest(t, nil)
			const key = "debian/Packages"
			require.NoError(t, store.Put(t.Context(), key, strings.NewReader("original"), PutOptions{IfAbsent: true}))
			original, err := store.Get(t.Context(), key)
			require.NoError(t, err)
			err = store.Put(t.Context(), key, strings.NewReader("updated"), tt.options(original.ETag))
			require.ErrorIs(t, err, tt.wantErr)
			current, err := store.Get(t.Context(), key)
			require.NoError(t, err)
			require.Equal(t, tt.wantBody, string(current.Data))
		})
	}
	store, _ := s3StoreForTest(t, nil)
	_, err := store.Get(t.Context(), "debian/missing")
	require.ErrorIs(t, err, ErrObjectNotFound)
	require.Error(t, store.Put(t.Context(), "debian/Packages", strings.NewReader("metadata"), PutOptions{}))
	require.Error(t, store.Put(t.Context(), "debian/Packages", strings.NewReader("metadata"), PutOptions{IfMatch: "old", IfAbsent: true}))
}

// TestS3CacheControl checks that a put sends Cache-Control as object metadata only when asked to.
func TestS3CacheControl(t *testing.T) {
	sent := make(map[string]string)
	store, _ := s3StoreForTest(t, func(r *http.Request) {
		if r.Method == http.MethodPut {
			sent[strings.TrimPrefix(r.URL.Path, "/test-bucket/")] = r.Header.Get("Cache-Control")
		}
	})
	require.NoError(t, store.Put(t.Context(), "debian/Packages.gz", strings.NewReader("index"), PutOptions{IfAbsent: true, CacheControl: "no-cache"}))
	require.NoError(t, store.Put(t.Context(), "debian/package.deb", strings.NewReader("package"), PutOptions{IfAbsent: true}))
	require.Equal(t, map[string]string{"debian/Packages.gz": "no-cache", "debian/package.deb": ""}, sent)
}

// TestS3MissingBucketIsNotEmpty checks that reading from a bucket that does not exist fails rather than reporting absent objects.
func TestS3MissingBucketIsNotEmpty(t *testing.T) {
	server := httptest.NewServer(gofakes3.New(s3mem.New()).Server())
	t.Cleanup(server.Close)
	store, err := NewS3Store(S3StoreConfig{
		Endpoint:        server.URL,
		Bucket:          "missing-bucket",
		AccessKeyID:     "test-access-key",
		SecretAccessKey: "test-secret-key",
	})
	require.NoError(t, err)
	_, err = store.Get(t.Context(), "debian/InRelease")
	require.ErrorContains(t, err, "NoSuchBucket")
	require.NotErrorIs(t, err, ErrObjectNotFound)
}

// TestS3ErrorRedaction checks that SDK API error messages do not expose endpoint details and cancellation remains identifiable.
func TestS3ErrorRedaction(t *testing.T) {
	err := storeError("put", "debian/Packages", &smithy.GenericAPIError{
		Code:    "AccessDenied",
		Message: "GET https://private-account.example.org/test-bucket: sensitive server detail",
	})
	require.ErrorContains(t, err, "AccessDenied")
	require.NotContains(t, err.Error(), "sensitive server detail")
	require.NotContains(t, err.Error(), "private-account.example.org")
	require.ErrorIs(t, storeError("get", "key", context.Canceled), context.Canceled)
}
