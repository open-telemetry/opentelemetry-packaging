// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDownloadFallback checks package fallback after missing, truncated, oversized, or corrupt primary responses.
func TestDownloadFallback(t *testing.T) {
	tests := []struct {
		name              string
		status            int
		body              string
		wantOriginCalls   int
		wantFallbackCalls int
	}{
		{
			name:              "valid origin",
			status:            http.StatusOK,
			body:              "package",
			wantOriginCalls:   1,
			wantFallbackCalls: 0,
		},
		{
			name:              "HTTP failure",
			status:            http.StatusNotFound,
			wantOriginCalls:   2,
			wantFallbackCalls: 1,
		},
		{
			name:              "short response",
			status:            http.StatusOK,
			body:              "short",
			wantOriginCalls:   1,
			wantFallbackCalls: 1,
		},
		{
			name:              "oversized response",
			status:            http.StatusOK,
			body:              "package with extra bytes",
			wantOriginCalls:   1,
			wantFallbackCalls: 1,
		},
		{
			name:              "checksum mismatch",
			status:            http.StatusOK,
			body:              "changed",
			wantOriginCalls:   1,
			wantFallbackCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fallbackCalls := 0
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackCalls++
				fmt.Fprint(w, "package")
			}))
			t.Cleanup(fallback.Close)
			originCalls := 0
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originCalls++
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			t.Cleanup(origin.Close)
			source := sourceForTest(t, origin.URL, fallback.URL)
			source.Retries = 1
			destination := filepath.Join(t.TempDir(), "package.deb")
			err := source.download(t.Context(), "debian", planPackage("debian", "1", "package"), destination)
			require.NoError(t, err)
			body, err := os.ReadFile(destination)
			require.NoError(t, err)
			require.Equal(t, []byte("package"), body, "fallback must replace all partial/stale bytes")
			require.Equal(t, tt.wantOriginCalls, originCalls)
			require.Equal(t, tt.wantFallbackCalls, fallbackCalls)
		})
	}
}

// TestDownloadRetriesInterruptedBody checks that retrying a truncated package response produces the complete staged file.
func TestDownloadRetriesInterruptedBody(t *testing.T) {
	calls := 0
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Length", "7")
			fmt.Fprint(w, "part")
			return
		}
		fmt.Fprint(w, "package")
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	source.Retries = 1
	destination := filepath.Join(t.TempDir(), "package.deb")
	require.NoError(t, source.download(t.Context(), "debian", planPackage("debian", "1", "package"), destination))
	body, err := os.ReadFile(destination)
	require.NoError(t, err)
	require.Equal(t, []byte("package"), body)
	require.Equal(t, 2, calls)
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// TestDownloadLargerThanMetadataLimit checks that package payloads larger than the metadata limit stream and verify successfully.
func TestDownloadLargerThanMetadataLimit(t *testing.T) {
	const size = maxMetadataSize + 1
	hash := sha256.New()
	_, err := io.CopyN(hash, zeroReader{}, size)
	require.NoError(t, err)
	pkg := Package{Path: "x86_64/large.rpm", Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(w, zeroReader{}, size)
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	destination := filepath.Join(t.TempDir(), "large.rpm")
	require.NoError(t, source.download(t.Context(), "rpm", pkg, destination))
	info, err := os.Stat(destination)
	require.NoError(t, err)
	require.Equal(t, int64(size), info.Size())
}
