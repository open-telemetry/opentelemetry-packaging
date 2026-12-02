// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package mirror verifies and mirrors signed package repositories without
// modifying the files or holding a signing key.
package mirror

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

const maxMetadataSize = 64 << 20

// Package describes a package file relative to its repository, as recorded in
// a verified index. SHA256 is a lowercase hexadecimal digest.
type Package struct {
	Path   string
	Size   int64
	SHA256 string
}

// Snapshot holds the original metadata bytes and the package entries they
// authenticate. Package payloads are downloaded separately, when planning a sync.
type Snapshot struct {
	Repository string
	Metadata   map[string][]byte
	Packages   map[string]Package
}

// Source reads repositories from an origin, using a fallback when a file cannot
// be fetched or fails its checksum. A Source makes no writes to either server.
type Source struct {
	origin      string
	fallback    string
	fingerprint string
	HTTP        *http.Client
	// Retries bounds both retries of a transient HTTP failure and restarts of
	// a repository whose metadata changed during the fetch.
	Retries int
	Backoff time.Duration
	Logf    func(format string, args ...any)
}

// NewSource requires both origin URLs and the primary signing key fingerprint.
// HTTP is accepted for local testing; production configuration should use HTTPS.
func NewSource(origin, fallback, fingerprint string) (*Source, error) {
	for _, raw := range []string{origin, fallback} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("invalid origin URL %q", raw)
		}
	}
	fingerprint = strings.ToUpper(fingerprint)
	decoded, err := hex.DecodeString(fingerprint)
	if err != nil || (len(decoded) != 20 && len(decoded) != 32) {
		return nil, errors.New("key fingerprint must be a full 40- or 64-digit hexadecimal fingerprint")
	}
	return &Source{
		origin: strings.TrimRight(origin, "/"), fallback: strings.TrimRight(fallback, "/"),
		fingerprint: fingerprint, HTTP: &http.Client{Timeout: 2 * time.Minute},
		Retries: 3, Backoff: 2 * time.Second,
	}, nil
}

// errInconsistent marks metadata that may have been republished mid-fetch.
var errInconsistent = errors.New("repository metadata is inconsistent")

func (s *Source) snapshot(ctx context.Context, repo string, fetch func(context.Context, string) (*Snapshot, error)) (*Snapshot, error) {
	if err := validPath(repo); err != nil || strings.Contains(repo, "/") {
		return nil, fmt.Errorf("invalid repository name %q", repo)
	}
	for attempt := 0; ; attempt++ {
		snapshot, err := fetch(ctx, repo)
		if err == nil {
			return snapshot, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(err, errInconsistent) || attempt >= s.Retries {
			return nil, fmt.Errorf("fetching %s: %w", repo, err)
		}
		if s.Logf != nil {
			s.Logf("restarting %s after inconsistent metadata: %v", repo, err)
		}
		if err := s.pause(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

func (s *Source) fetch(ctx context.Context, repo, name string, check func([]byte) error) ([]byte, error) {
	if err := validPath(name); err != nil {
		return nil, err
	}
	var failures []error
	for i, origin := range []string{s.origin, s.fallback} {
		if i == 1 && origin == s.origin {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, err := s.get(ctx, origin+"/"+repo+"/"+name)
		if err == nil && check != nil {
			err = check(body)
		}
		if err == nil {
			return body, nil
		}
		failures = append(failures, err)
		if i == 0 && s.fallback != s.origin && s.Logf != nil {
			s.Logf("using fallback for %s/%s: %v", repo, name, err)
		}
	}
	return nil, fmt.Errorf("fetching %s/%s: %w", repo, name, errors.Join(failures...))
}

func (s *Source) get(ctx context.Context, target string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		// Checksums refer to the original bytes, including files named *.gz.
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := s.HTTP.Do(req)
		retry := err != nil
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				var body []byte
				body, err = readMetadata(resp.Body)
				resp.Body.Close()
				if err == nil {
					return body, nil
				}
				retry = true
			} else {
				resp.Body.Close()
				err = fmt.Errorf("GET %s: %s", target, resp.Status)
				// OBS's download server can lag behind the publisher with 404s.
				retry = resp.StatusCode == 404 || resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !retry || attempt >= s.Retries {
			return nil, err
		}
		if s.Logf != nil {
			s.Logf("retrying %s: %v", target, err)
		}
		if err := s.pause(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

func (s *Source) pause(ctx context.Context, attempt int) error {
	delay := min(s.Backoff, 30*time.Second)
	for range attempt {
		delay = min(delay*2, 30*time.Second)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func readMetadata(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxMetadataSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxMetadataSize {
		return nil, errors.New("metadata exceeds 64 MiB limit")
	}
	return body, nil
}

// Metadata paths become both URLs and bucket keys. Reject aliases and URL
// components so a signed index cannot escape its repository or overwrite keys.
func validPath(name string) error {
	if name == "" || name == "." || strings.HasPrefix(name, "/") || path.Clean(name) != name || strings.ContainsAny(name, "\\%?#:") || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 127 }) || name == ".." || strings.HasPrefix(name, "../") {
		return fmt.Errorf("invalid repository path %q", name)
	}
	return nil
}
