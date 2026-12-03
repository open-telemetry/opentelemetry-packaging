// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/template"
	"time"
)

const rpmRepoFilename = "opentelemetry.repo"

//go:embed opentelemetry.repo.tmpl
var rpmRepoTemplateSource string

var rpmRepoTemplate = template.Must(template.New(rpmRepoFilename).Parse(rpmRepoTemplateSource))

// SyncOptions configures one complete sync. Wait is a bounded publication
// window, not a requirement that a release must have changed every repository.
type SyncOptions struct {
	Repositories []string
	BaseURL      string
	Snapshots    int
	DryRun       bool
	Wait         time.Duration
	PollInterval time.Duration
	Logf         func(format string, args ...any)
}

// Result records the work performed or proposed by a dry run.
type Result struct {
	DryRun       bool
	Repositories int
	Packages     int
	Metadata     int
	Pruned       int
	Removed      int
}

// WriteSummary writes a short GitHub-compatible job summary.
func (r Result) WriteSummary(w io.Writer) error {
	mode := "Published"
	if r.DryRun {
		mode = "Dry run"
	}
	_, err := fmt.Fprintf(w, "## Repository mirror\n\n%s: %d repositories, %d new packages, %d changed metadata files, %d snapshot objects to prune, %d unlisted packages retained.\n", mode, r.Repositories, r.Packages, r.Metadata, r.Pruned, r.Removed)
	return err
}

// Sync verifies the origin and all new downloads before making bucket writes.
// DryRun follows the same preparation path and returns before the first put.
func Sync(ctx context.Context, source *Source, store Store, options SyncOptions) (*Result, error) {
	if options.Snapshots < 1 || options.Wait < 0 || options.PollInterval < 0 {
		return nil, errors.New("snapshot retention must be positive and wait intervals nonnegative")
	}
	repoFile, err := RepoFile(options.BaseURL)
	if err != nil {
		return nil, err
	}
	if len(options.Repositories) == 0 {
		return nil, errors.New("at least one repository is required")
	}
	seen := make(map[string]struct{})
	for _, repo := range options.Repositories {
		_, duplicate := seen[repo]
		if validPath(repo) != nil || strings.Contains(repo, "/") || duplicate {
			return nil, fmt.Errorf("invalid or duplicate repository %q", repo)
		}
		seen[repo] = struct{}{}
	}
	snapshots, err := source.waitForPublication(ctx, store, options)
	if err != nil {
		return nil, err
	}
	for _, snapshot := range snapshots {
		if snapshot.Repository == "rpm" {
			snapshot.Metadata[rpmRepoFilename] = repoFile
		}
	}
	plan, err := source.Prepare(ctx, store, snapshots, "")
	if err != nil {
		return nil, err
	}
	defer plan.Close()
	publication, err := plan.Publication(ctx, store, options.Snapshots, time.Now())
	if err != nil {
		return nil, err
	}
	publication.Logf = options.Logf
	result := &Result{DryRun: options.DryRun, Repositories: len(plan.Repositories), Packages: len(plan.NewPackages), Pruned: len(publication.PruneKeys)}
	for _, file := range plan.NewPackages {
		publication.log("new package: %s", file.Key())
	}
	for _, repo := range plan.Repositories {
		result.Metadata += len(repo.ChangedMetadata)
		result.Removed += len(repo.RemovedPackages)
		for _, name := range repo.ChangedMetadata {
			publication.log("changed metadata: %s/%s", repo.Snapshot.Repository, name)
		}
		if publication.BackupRepositories[repo.Snapshot.Repository] {
			publication.log("metadata backup planned: "+snapshotsPrefix+"%s/%s/", publication.SnapshotID, repo.Snapshot.Repository)
		} else if len(repo.ChangedMetadata) != 0 && len(repo.Current) != 0 {
			publication.log("previous metadata for %s is incomplete or fails signature verification; retaining existing rollback snapshots", repo.Snapshot.Repository)
		}
		for _, pkg := range repo.RemovedPackages {
			publication.log("unlisted package retained: %s/%s", repo.Snapshot.Repository, pkg.Path)
		}
	}
	for _, key := range publication.PruneKeys {
		publication.log("snapshot object to prune: %s", key)
	}
	if !plan.Changed() {
		publication.log("nothing new; no bucket writes")
		return result, nil
	}
	if options.DryRun {
		publication.log("dry run complete; no bucket writes")
		return result, nil
	}
	if err := publication.Apply(ctx, store); err != nil {
		return nil, err
	}
	return result, nil
}

// RepoFile generates the only repository file whose bytes differ from OBS.
func RepoFile(baseURL string) ([]byte, error) {
	if _, err := parseHTTPURL(baseURL); err != nil {
		return nil, fmt.Errorf("mirror base URL: %w", err)
	}
	var buf bytes.Buffer
	if err := rpmRepoTemplate.Execute(&buf, strings.TrimRight(baseURL, "/")); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func entryPoint(repo string) string {
	if repo == "rpm" {
		return "repodata/repomd.xml"
	}
	return "InRelease"
}

func (s *Source) waitForPublication(ctx context.Context, store ObjectReader, options SyncOptions) ([]*Snapshot, error) {
	baseline := make(map[string][]byte)
	if options.Wait > 0 {
		for _, repo := range options.Repositories {
			object, err := store.Get(ctx, repo+"/"+entryPoint(repo))
			if err != nil && !errors.Is(err, ErrObjectNotFound) {
				return nil, err
			}
			baseline[repo] = object.Data
		}
	}
	interval := options.PollInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	deadline := time.Now().Add(options.Wait)
	var latest []*Snapshot
	var lastErr error
	for {
		fetchCtx := ctx
		cancel := func() {}
		if options.Wait > 0 {
			fetchCtx, cancel = context.WithDeadline(ctx, deadline)
		}
		var snapshots []*Snapshot
		lastErr = nil
		allChanged := true
		for _, repo := range options.Repositories {
			fetch := s.FetchDEB
			if repo == "rpm" {
				fetch = s.FetchRPM
			}
			snapshot, err := fetch(fetchCtx, repo)
			if err != nil {
				lastErr = err
				break
			}
			if bytes.Equal(snapshot.Metadata[entryPoint(repo)], baseline[repo]) {
				allChanged = false
			}
			snapshots = append(snapshots, snapshot)
		}
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if lastErr == nil {
			latest = snapshots
			if options.Wait == 0 || allChanged {
				return latest, nil
			}
		} else if options.Wait == 0 || (!errors.Is(lastErr, ErrOriginNotReady) && !errors.Is(lastErr, errInconsistent) && !errors.Is(lastErr, context.DeadlineExceeded)) {
			return nil, lastErr
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr != nil {
				return nil, fmt.Errorf("origin not verified before publication wait expired: %w", lastErr)
			}
			return latest, nil
		}
		if options.Logf != nil {
			options.Logf("waiting for all configured repositories to publish (%s remaining)", remaining.Round(time.Second))
		}
		timer := time.NewTimer(min(interval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if time.Until(deadline) <= 0 {
			if lastErr != nil {
				return nil, fmt.Errorf("origin not verified before publication wait expired: %w", lastErr)
			}
			return latest, nil
		}
	}
}
