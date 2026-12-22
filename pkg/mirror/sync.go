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

// SyncOptions configures one complete sync. Wait bounds how long Publication
// may report unpublished repositories before the origin is fetched; a zero Wait
// fetches the origin's current state without asking Publication.
type SyncOptions struct {
	Repositories []string
	BaseURL      string
	Snapshots    int
	DryRun       bool
	Wait         time.Duration
	PollInterval time.Duration
	Publication  PublicationState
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
	Pages        int
}

// WriteSummary writes a short GitHub-compatible job summary.
func (r Result) WriteSummary(w io.Writer) error {
	mode := "Published"
	if r.DryRun {
		mode = "Dry run"
	}
	_, err := fmt.Fprintf(w, "## Repository mirror\n\n%s: %d repositories, %d new packages, %d changed metadata files, %d changed pages, %d snapshot objects to prune, %d unlisted packages retained.\n", mode, r.Repositories, r.Packages, r.Metadata, r.Pages, r.Pruned, r.Removed)
	return err
}

// Sync verifies the origin and all new downloads before making bucket writes.
// DryRun follows the same preparation path and returns before the first put.
func Sync(ctx context.Context, source *Source, store Store, options SyncOptions) (*Result, error) {
	if options.Snapshots < 1 || options.Wait < 0 || options.PollInterval < 0 {
		return nil, errors.New("snapshot retention must be positive and wait intervals nonnegative")
	}
	if options.Wait > 0 && options.Publication == nil {
		return nil, errors.New("a publication wait requires the origin's publication state")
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
		if validRepository(repo) != nil || duplicate {
			return nil, fmt.Errorf("invalid or duplicate repository %q", repo)
		}
		seen[repo] = struct{}{}
	}
	pages, err := SitePages(options.BaseURL, options.Repositories)
	if err != nil {
		return nil, err
	}
	if err := waitForPublication(ctx, options); err != nil {
		return nil, err
	}
	var snapshots []*Snapshot
	for _, repo := range options.Repositories {
		fetch := source.FetchDEB
		if repo == "rpm" {
			fetch = source.FetchRPM
		}
		snapshot, err := fetch(ctx, repo)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, snapshot)
	}
	for _, snapshot := range snapshots {
		if snapshot.PackageExtension == ".rpm" {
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
	siteUpdates, err := planSite(ctx, store, pages)
	if err != nil {
		return nil, err
	}
	result.Pages = len(siteUpdates)
	for _, update := range siteUpdates {
		publication.log("changed page: %s", update.Key)
	}
	if !plan.Changed() && len(siteUpdates) == 0 {
		publication.log("nothing new; no bucket writes")
		return result, nil
	}
	if options.DryRun {
		publication.log("dry run complete; no bucket writes")
		return result, nil
	}
	if plan.Changed() {
		if err := publication.Apply(ctx, store); err != nil {
			return nil, err
		}
	}
	if err := publishSite(ctx, store, siteUpdates, options.Logf); err != nil {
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

// waitForPublication polls the origin's publication state until every
// configured repository is published, so a sync never mirrors a release that
// is still partway through publication.
func waitForPublication(ctx context.Context, options SyncOptions) error {
	if options.Wait == 0 {
		return nil
	}
	interval := options.PollInterval
	if interval == 0 {
		interval = 30 * time.Second
	}
	deadline := time.Now().Add(options.Wait)
	for {
		// The last poll is not cut short by the deadline, so the window
		// always ends with a definite answer rather than a cancelled request.
		pending, err := options.Publication.Unpublished(ctx, options.Repositories)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("origin did not finish publishing within %s: %s", options.Wait, strings.Join(pending, ", "))
		}
		if options.Logf != nil {
			options.Logf("waiting for the origin to publish %s (%s remaining)", strings.Join(pending, ", "), remaining.Round(time.Second))
		}
		timer := time.NewTimer(min(interval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
