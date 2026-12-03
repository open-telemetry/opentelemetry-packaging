// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds environment and command-line settings. Values remain strings
// until validation so flags can override invalid environment values.
// AccessKeyID, SecretAccessKey, and the OBS credentials are supplied only
// through the environment.
type Config struct {
	S3StoreConfig
	Origin         string
	FallbackOrigin string
	KeyFingerprint string
	BaseURL        string
	Repositories   string
	Snapshots      string
	DryRun         string
	Wait           string
	OBSProject     string
	OBSUsername    string
	OBSPassword    string
}

// ConfigFromEnv reads mirror settings without validating them or doing I/O
// beyond reading the environment. Mount flags before calling Validate.
func ConfigFromEnv() *Config {
	return &Config{
		Origin:          os.Getenv("MIRROR_ORIGIN"),
		FallbackOrigin:  os.Getenv("MIRROR_FALLBACK_ORIGIN"),
		KeyFingerprint:  os.Getenv("MIRROR_KEY_FINGERPRINT"),
		BaseURL:         os.Getenv("MIRROR_BASE_URL"),
		Endpoint:        os.Getenv("R2_ENDPOINT"),
		Bucket:          os.Getenv("R2_BUCKET"),
		AccessKeyID:     os.Getenv("R2_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("R2_SECRET_ACCESS_KEY"),
		Repositories:    os.Getenv("MIRROR_REPOS"),
		Snapshots:       os.Getenv("MIRROR_SNAPSHOTS"),
		DryRun:          os.Getenv("MIRROR_DRY_RUN"),
		Wait:            os.Getenv("MIRROR_WAIT"),
		OBSProject:      os.Getenv("MIRROR_OBS_PROJECT"),
		OBSUsername:     os.Getenv("OBS_USERNAME"),
		OBSPassword:     os.Getenv("OBS_PASSWORD"),
	}
}

// MountConfigFlags registers flag overrides on the caller's flag set.
// Credentials have no flags, and help does not reveal the endpoint default.
func MountConfigFlags(c *Config, fs *flag.FlagSet) {
	fs.StringVar(&c.Origin, "origin", c.Origin, "Origin repository base URL (MIRROR_ORIGIN)")
	fs.StringVar(&c.FallbackOrigin, "fallback-origin", c.FallbackOrigin, "Fallback origin base URL (MIRROR_FALLBACK_ORIGIN)")
	fs.StringVar(&c.KeyFingerprint, "key-fingerprint", c.KeyFingerprint, "Pinned primary key fingerprint (MIRROR_KEY_FINGERPRINT)")
	fs.StringVar(&c.BaseURL, "base-url", c.BaseURL, "Public mirror base URL (MIRROR_BASE_URL)")
	fs.Func("endpoint", "R2 account endpoint (R2_ENDPOINT)", func(value string) error {
		c.Endpoint = value
		return nil
	})
	fs.StringVar(&c.Bucket, "bucket", c.Bucket, "R2 bucket (R2_BUCKET)")
	fs.StringVar(&c.Repositories, "repos", c.Repositories, "Comma-separated repositories; rpm uses RPM, others use flat DEB (MIRROR_REPOS)")
	fs.StringVar(&c.Snapshots, "snapshots", c.Snapshots, "Number of metadata snapshots per repository (MIRROR_SNAPSHOTS)")
	fs.StringVar(&c.Wait, "wait", c.Wait, "Publication wait duration; off when unset (MIRROR_WAIT)")
	fs.StringVar(&c.OBSProject, "obs-project", c.OBSProject, "OBS project the origin serves, checked during a publication wait (MIRROR_OBS_PROJECT)")
	fs.BoolFunc("dry-run", "Verify and report without bucket writes (MIRROR_DRY_RUN)", func(value string) error {
		c.DryRun = value
		return nil
	})
}

// Validate checks all required settings and their values without network I/O.
func (c Config) Validate() error {
	var missing []string
	requireSetting := func(name, value string) {
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
		}
	}
	requireSetting("MIRROR_ORIGIN (-origin)", c.Origin)
	requireSetting("MIRROR_FALLBACK_ORIGIN (-fallback-origin)", c.FallbackOrigin)
	requireSetting("MIRROR_REPOS (-repos)", c.Repositories)
	requireSetting("MIRROR_KEY_FINGERPRINT (-key-fingerprint)", c.KeyFingerprint)
	requireSetting("MIRROR_BASE_URL (-base-url)", c.BaseURL)
	requireSetting("MIRROR_SNAPSHOTS (-snapshots)", c.Snapshots)
	requireSetting("R2_ENDPOINT (-endpoint)", c.Endpoint)
	requireSetting("R2_BUCKET (-bucket)", c.Bucket)
	requireSetting("R2_ACCESS_KEY_ID", c.AccessKeyID)
	requireSetting("R2_SECRET_ACCESS_KEY", c.SecretAccessKey)
	// Only a publication wait asks OBS whether the origin has published.
	if wait, err := time.ParseDuration(cmp.Or(c.Wait, "0s")); err == nil && wait > 0 {
		requireSetting("MIRROR_OBS_PROJECT (-obs-project)", c.OBSProject)
		requireSetting("OBS_USERNAME", c.OBSUsername)
		requireSetting("OBS_PASSWORD", c.OBSPassword)
	}
	if len(missing) != 0 {
		return fmt.Errorf("missing required settings: %s", strings.Join(missing, ", "))
	}
	_, optionsErr := c.syncOptions()
	_, sourceErr := NewSource(c.Origin, c.FallbackOrigin, c.KeyFingerprint)
	_, storeErr := NewS3Store(c.S3StoreConfig)
	_, baseErr := RepoFile(c.BaseURL)
	return errors.Join(optionsErr, sourceErr, storeErr, baseErr)
}

func (c Config) syncOptions() (SyncOptions, error) {
	var options SyncOptions
	var failures []error
	var err error
	options.Snapshots, err = strconv.Atoi(c.Snapshots)
	if err != nil || options.Snapshots < 1 {
		failures = append(failures, errors.New("MIRROR_SNAPSHOTS (-snapshots) must be a positive integer"))
	}
	options.Wait, err = time.ParseDuration(cmp.Or(c.Wait, "0s"))
	if err != nil || options.Wait < 0 {
		failures = append(failures, errors.New("MIRROR_WAIT (-wait) must be a nonnegative duration"))
	}
	options.DryRun, err = strconv.ParseBool(cmp.Or(c.DryRun, "false"))
	if err != nil {
		failures = append(failures, errors.New("MIRROR_DRY_RUN (-dry-run) must be a boolean"))
	}
	seen := make(map[string]struct{})
	for repo := range strings.SplitSeq(c.Repositories, ",") {
		repo = strings.TrimSpace(repo)
		_, duplicate := seen[repo]
		if validPath(repo) != nil || strings.Contains(repo, "/") || duplicate {
			failures = append(failures, errors.New("MIRROR_REPOS (-repos) must contain distinct repository names"))
			break
		}
		seen[repo] = struct{}{}
		options.Repositories = append(options.Repositories, repo)
	}
	options.BaseURL = c.BaseURL
	return options, errors.Join(failures...)
}
