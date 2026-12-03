// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrObjectNotFound is returned by ObjectReader.Get for an absent bucket key.
// Other errors, including permission failures, must not be treated as absence.
var ErrObjectNotFound = errors.New("bucket object not found")

// Object is a metadata object's original bytes and the ETag returned with them.
// ETag is retained verbatim for conditional writes in the publishing stage.
type Object struct {
	Data []byte
	ETag string
}

// ObjectReader reads metadata through the authenticated storage API, avoiding
// stale CDN responses. Preparing a plan never requests package objects.
type ObjectReader interface {
	Get(ctx context.Context, key string) (Object, error)
}

// RepositoryPlan compares a verified origin snapshot with the current bucket
// metadata. Names in Current and ChangedMetadata are relative to the repository.
// Current includes old RPM indexes for the metadata backup made before a sync.
type RepositoryPlan struct {
	Snapshot        *Snapshot
	Current         map[string]Object
	ChangedMetadata []string
	RemovedPackages []Package
}

// PackageFile is a new package downloaded and verified against its signed index.
type PackageFile struct {
	Repository string
	Package    Package
	Filename   string
}

// Key returns the package's bucket key.
func (f PackageFile) Key() string { return f.Repository + "/" + f.Package.Path }

// Plan contains the data needed for a dry run or subsequent publishing stage.
// Repositories, changed metadata names, and package lists are sorted by name.
// Call Close after inspecting or applying it to remove downloaded packages.
type Plan struct {
	Repositories []RepositoryPlan
	NewPackages  []PackageFile
	directory    string
}

// Changed reports whether the plan contains packages or metadata to upload.
func (p *Plan) Changed() bool {
	if len(p.NewPackages) != 0 {
		return true
	}
	for _, repo := range p.Repositories {
		if len(repo.ChangedMetadata) != 0 {
			return true
		}
	}
	return false
}

// Close removes only the private temporary directory this plan created.
func (p *Plan) Close() error {
	if p.directory == "" {
		return nil
	}
	if err := os.RemoveAll(p.directory); err != nil {
		return err
	}
	p.directory = ""
	return nil
}

// Prepare compares snapshots from FetchDEB/FetchRPM with the bucket's current
// indexes, then downloads new packages into a private directory under parent.
// An empty parent uses the system temporary directory. All repositories are
// checked for immutable-name conflicts before any package is downloaded.
// On failure, no plan is returned and temporary downloads are removed.
func (s *Source) Prepare(ctx context.Context, bucket ObjectReader, snapshots []*Snapshot, parent string) (_ *Plan, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(snapshots) == 0 {
		return nil, errors.New("at least one repository snapshot is required")
	}
	if bucket == nil {
		return nil, errors.New("bucket metadata reader is required")
	}
	plan := &Plan{}
	defer func() {
		if err != nil {
			err = errors.Join(err, plan.Close())
		}
	}()
	seen := make(map[string]struct{})
	for _, snapshot := range snapshots {
		if snapshot == nil {
			return nil, errors.New("nil repository snapshot")
		}
		repo := snapshot.Repository
		if err := validPath(repo); err != nil || strings.Contains(repo, "/") {
			return nil, fmt.Errorf("invalid repository name %q", repo)
		}
		if _, exists := seen[repo]; exists {
			return nil, fmt.Errorf("duplicate repository %q", repo)
		}
		seen[repo] = struct{}{}
		current, previous, err := readCurrent(ctx, bucket, snapshot)
		if err != nil {
			return nil, fmt.Errorf("reading current %s metadata: %w", repo, err)
		}
		entry := RepositoryPlan{Snapshot: snapshot, Current: current}
		for _, name := range slices.Sorted(maps.Keys(snapshot.Packages)) {
			pkg := snapshot.Packages[name]
			if pkg.Path != name {
				return nil, fmt.Errorf("package path %q does not match index key %q", pkg.Path, name)
			}
			// Validate before using the indexed path to create a local file.
			if _, err := packageEntry(pkg.Path, pkg.Size, pkg.SHA256, snapshot.PackageExtension); err != nil {
				return nil, err
			}
			if old, exists := previous[name]; exists {
				if old.SHA256 != pkg.SHA256 || old.Size != pkg.Size {
					return nil, fmt.Errorf("immutable package changed: %s/%s", repo, name)
				}
				continue
			}
			plan.NewPackages = append(plan.NewPackages, PackageFile{Repository: repo, Package: pkg})
		}
		for _, name := range slices.Sorted(maps.Keys(previous)) {
			if _, exists := snapshot.Packages[name]; !exists {
				entry.RemovedPackages = append(entry.RemovedPackages, previous[name])
			}
		}
		for _, name := range slices.Sorted(maps.Keys(snapshot.Metadata)) {
			old, exists := current[name]
			if !exists || !bytes.Equal(old.Data, snapshot.Metadata[name]) {
				entry.ChangedMetadata = append(entry.ChangedMetadata, name)
			}
		}
		plan.Repositories = append(plan.Repositories, entry)
	}
	slices.SortFunc(plan.Repositories, func(a, b RepositoryPlan) int {
		return cmp.Compare(a.Snapshot.Repository, b.Snapshot.Repository)
	})
	slices.SortFunc(plan.NewPackages, func(a, b PackageFile) int { return cmp.Compare(a.Key(), b.Key()) })
	if len(plan.NewPackages) == 0 {
		return plan, nil
	}
	plan.directory, err = os.MkdirTemp(parent, "repo-mirror-")
	if err != nil {
		return nil, err
	}
	for i := range plan.NewPackages {
		file := &plan.NewPackages[i]
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file.Filename = filepath.Join(plan.directory, file.Repository, filepath.FromSlash(file.Package.Path))
		if err := os.MkdirAll(filepath.Dir(file.Filename), 0o700); err != nil {
			return nil, err
		}
		if err := s.download(ctx, file.Repository, file.Package, file.Filename); err != nil {
			return nil, err
		}
	}
	return plan, nil
}
