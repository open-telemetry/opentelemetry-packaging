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
	"path"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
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
	Repository       string
	PackageExtension string // .deb or .rpm, set by the corresponding origin reader.
	Metadata         map[string][]byte
	Packages         map[string]Package
}

// IndexFile returns the relative repository index path after checking that the
// metadata contains exactly the index required by the declared package extension.
func (s *Snapshot) IndexFile() (string, error) {
	deb := s.PackageExtension == ".deb"
	rpm := s.PackageExtension == ".rpm"
	_, hasDEBIndex := s.Metadata["Packages"]
	_, hasRPMIndex := s.Metadata["repodata/repomd.xml"]
	if (!deb && !rpm) || deb != hasDEBIndex || rpm != hasRPMIndex {
		return "", errors.New("snapshot package extension must match exactly one DEB or RPM package index")
	}
	if rpm {
		return "repodata/repomd.xml", nil
	}
	return "Packages", nil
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
		if _, err := parseHTTPURL(raw); err != nil {
			return nil, fmt.Errorf("invalid origin URL: %w", err)
		}
	}
	fingerprint = strings.ToUpper(fingerprint)
	decoded, err := hex.DecodeString(fingerprint)
	if err != nil || (len(decoded) != 20 && len(decoded) != 32) {
		return nil, errors.New("key fingerprint must be a full 40- or 64-digit hexadecimal fingerprint")
	}
	return &Source{
		origin:      strings.TrimRight(origin, "/"),
		fallback:    strings.TrimRight(fallback, "/"),
		fingerprint: fingerprint,
		HTTP:        &http.Client{Timeout: 2 * time.Minute},
		Retries:     3,
		Backoff:     2 * time.Second,
	}, nil
}

// errInconsistent marks metadata that may have been republished mid-fetch.
var errInconsistent = errors.New("repository metadata is inconsistent")

// ErrOriginNotReady marks transient origin failures after request retries are
// exhausted. A caller with a publication wait can poll again within its budget.
var ErrOriginNotReady = errors.New("origin is not ready")

func (s *Source) snapshot(ctx context.Context, repo string, fetch func(context.Context, string) (*Snapshot, error)) (*Snapshot, error) {
	if err := validRepository(repo); err != nil {
		return nil, err
	}
	var snapshot *Snapshot
	err := s.retry(ctx, func() error {
		var err error
		snapshot, err = fetch(ctx, repo)
		if err != nil && !errors.Is(err, errInconsistent) {
			return backoff.Permanent(err)
		}
		return err
	}, func(err error, delay time.Duration) {
		if s.Logf != nil {
			s.Logf("restarting %s after inconsistent metadata in %s: %v", repo, delay, err)
		}
	})
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", repo, err)
	}
	return snapshot, nil
}

func (s *Source) fetch(ctx context.Context, repo, name string, check func([]byte) error) ([]byte, error) {
	var body []byte
	err := s.fromOrigins(ctx, repo, name, func(target string) error {
		err := s.get(ctx, target, func(r io.Reader) error {
			var err error
			body, err = readMetadata(r)
			return err
		})
		if err == nil && check != nil {
			err = check(body)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

func (s *Source) fromOrigins(ctx context.Context, repo, name string, fetch func(string) error) error {
	if err := validPath(name); err != nil {
		return err
	}
	var failures []error
	for i, origin := range []string{s.origin, s.fallback} {
		if i == 1 && origin == s.origin {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fetch(origin + "/" + repo + "/" + name)
		if err == nil {
			return nil
		}
		failures = append(failures, err)
		if i == 0 && s.fallback != s.origin && s.Logf != nil {
			s.Logf("using fallback for %s/%s: %v", repo, name, err)
		}
	}
	return fmt.Errorf("fetching %s/%s: %w", repo, name, errors.Join(failures...))
}

// get retries transport and response read failures. A checksum failure moves
// straight to the fallback origin rather than downloading the same stale
// response again, and any other error of consume fails the request at once.
// get owns and closes each response body after consume returns, including on error.
func (s *Source) get(ctx context.Context, target string, consume func(io.Reader) error) error {
	return s.retry(ctx, func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return backoff.Permanent(err)
		}
		// Checksums refer to the original bytes, including files named *.gz.
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrOriginNotReady, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			err := consume(bodyReader{resp.Body})
			if err == nil {
				return nil
			}
			// Only a failure to read the response is worth another request;
			// a size limit or a local disk error would fail the same way.
			if _, ok := errors.AsType[bodyError](err); ok {
				return fmt.Errorf("%w: %w", ErrOriginNotReady, err)
			}
			return backoff.Permanent(err)
		}
		err = fmt.Errorf("GET %s: %s", target, resp.Status)
		// OBS's download server can lag behind the publisher with 404s.
		if resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode >= http.StatusInternalServerError {
			return fmt.Errorf("%w: %w", ErrOriginNotReady, err)
		}
		return backoff.Permanent(err)
	}, func(err error, delay time.Duration) {
		if s.Logf != nil {
			s.Logf("retrying %s in %s: %v", target, delay, err)
		}
	})
}

// bodyError marks a failure to read a response body, as opposed to an error
// of the code consuming it.
type bodyError struct{ err error }

func (e bodyError) Error() string { return e.err.Error() }
func (e bodyError) Unwrap() error { return e.err }

type bodyReader struct{ r io.Reader }

func (b bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		err = bodyError{err}
	}
	return n, err
}

func (s *Source) retry(ctx context.Context, operation backoff.Operation, notify backoff.Notify) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	policy := backoff.NewExponentialBackOff(
		backoff.WithInitialInterval(max(0, min(s.Backoff, 30*time.Second))),
		backoff.WithMultiplier(2),
		backoff.WithMaxInterval(30*time.Second),
		backoff.WithRandomizationFactor(0),
		backoff.WithMaxElapsedTime(0),
	)
	limited := backoff.WithMaxRetries(policy, uint64(max(0, s.Retries)))
	err := backoff.RetryNotify(operation, backoff.WithContext(limited, ctx), notify)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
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

// validRepository checks a repository name, which is a single path segment.
func validRepository(repo string) error {
	if validPath(repo) != nil || strings.Contains(repo, "/") {
		return fmt.Errorf("invalid repository name %q", repo)
	}
	return nil
}

// Metadata paths become both URLs and bucket keys. Reject aliases and URL
// components so a signed index cannot escape its repository or overwrite keys.
func validPath(name string) error {
	if name == "" ||
		name == "." ||
		name == ".." ||
		strings.HasPrefix(name, "/") ||
		strings.HasPrefix(name, "../") ||
		path.Clean(name) != name ||
		strings.ContainsAny(name, "\\%?#:") ||
		strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 127 }) {
		return fmt.Errorf("invalid repository path %q", name)
	}
	return nil
}
