// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testFingerprint = "0123456789012345678901234567890123456789"

func sourceForTest(t *testing.T, origin, fallback string) *Source {
	t.Helper()
	s, err := NewSource(origin, fallback, testFingerprint)
	require.NoError(t, err)
	s.Retries = 0
	s.Backoff = 0
	return s
}

func serveFiles(t *testing.T, files map[string][]byte) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		data, ok := files[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestSourceFallback(t *testing.T) {
	for _, mode := range []string{"success", "http failure", "checksum failure"} {
		t.Run(mode, func(t *testing.T) {
			fallbackCalls := 0
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fallbackCalls++
				assert.Equal(t, "/base/debian/Packages", r.URL.Path)
				fmt.Fprint(w, "valid")
			}))
			t.Cleanup(fallback.Close)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "identity", r.Header.Get("Accept-Encoding"))
				switch mode {
				case "success":
					fmt.Fprint(w, "valid")
				case "http failure":
					w.WriteHeader(http.StatusNotFound)
				case "checksum failure":
					fmt.Fprint(w, "stale")
				}
			}))
			t.Cleanup(origin.Close)
			s := sourceForTest(t, origin.URL+"/base", fallback.URL+"/base")
			body, err := s.fetch(t.Context(), "debian", "Packages", func(data []byte) error {
				if string(data) != "valid" {
					return errInconsistent
				}
				return nil
			})
			require.NoError(t, err)
			require.Equal(t, "valid", string(body))
			if mode == "success" {
				require.Zero(t, fallbackCalls)
			} else {
				require.Equal(t, 1, fallbackCalls)
			}
		})
	}
}

func TestSourceRetries(t *testing.T) {
	for _, status := range []int{404, 408, 429, 500, 503, 403} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					w.WriteHeader(status)
					return
				}
				fmt.Fprint(w, "ready")
			}))
			t.Cleanup(server.Close)
			s := sourceForTest(t, server.URL, server.URL)
			s.Retries = 1
			data, err := s.fetch(t.Context(), "rpm", "repodata/repomd.xml", nil)
			if status == 403 {
				require.ErrorContains(t, err, "403")
				require.Equal(t, 1, calls)
			} else {
				require.NoError(t, err)
				require.Equal(t, "ready", string(data))
				require.Equal(t, 2, calls)
			}
		})
	}
}

func TestSourceCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	s := sourceForTest(t, server.URL, server.URL)
	s.Retries = 3
	s.Backoff = time.Hour
	_, err := s.fetch(ctx, "rpm", "repodata/repomd.xml", nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
	require.ErrorIs(t, s.pause(ctx, 0), context.Canceled)
}

func TestSourceRetryLimit(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	s := sourceForTest(t, server.URL, server.URL)
	s.Retries = 2
	_, err := s.fetch(t.Context(), "debian", "InRelease", nil)
	require.ErrorContains(t, err, "404")
	require.Equal(t, 3, calls)
}

func TestSourceValidation(t *testing.T) {
	for _, raw := range []string{"", "relative/path", "ftp://example.org", "https://example.org?query=1", "https://example.org/#fragment", "https://user:password@example.org"} {
		_, err := NewSource(raw, "https://example.org", testFingerprint)
		require.Error(t, err)
		_, err = NewSource("https://example.org", raw, testFingerprint)
		require.Error(t, err)
	}
	for _, pin := range []string{"", "01234567", strings.Repeat("z", 40)} {
		_, err := NewSource("https://example.org", "https://fallback.example.org", pin)
		require.Error(t, err)
	}
	s := sourceForTest(t, "https://example.org", "https://fallback.example.org")
	for _, repo := range []string{"", "../rpm", "rpm/other", "rpm?query"} {
		_, err := s.FetchDEB(t.Context(), repo)
		require.ErrorContains(t, err, "invalid repository")
	}
	for _, name := range []string{"../escape.deb", "/absolute", "amd64/../../escape", "https://other/package.deb", "amd64/%2e%2e/a.deb", "amd64/a.deb?query", "amd64/a.deb#fragment", "amd64\\a.deb", "amd64/./a.deb", "amd64//a.deb"} {
		require.Error(t, validPath(name), name)
	}
}

func TestSourceRetriesInterruptedBody(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, "truncated")
			return
		}
		fmt.Fprint(w, "complete")
	}))
	t.Cleanup(server.Close)
	s := sourceForTest(t, server.URL, server.URL)
	s.Retries = 1
	body, err := s.fetch(t.Context(), "debian", "Packages", nil)
	require.NoError(t, err)
	require.Equal(t, "complete", string(body))
	require.Equal(t, 2, calls)
}
