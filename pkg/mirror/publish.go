// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	snapshotsDir       = "_snapshots"
	snapshotsPrefix    = snapshotsDir + "/"
	snapshotTimeLayout = "20060102T150405.000000000Z"
	snapshotComplete   = "_complete"
	// abandonedSnapshotAge is how old a backup without its _complete object
	// must be before it is pruned. Runs are serialized and take minutes, so
	// such a backup is left over from a failed run rather than in progress.
	abandonedSnapshotAge = 24 * time.Hour
)

// Publication adds metadata backups and retention to a fully verified plan.
// PruneKeys are computed before writes, including in a dry run, but deleted
// only after every repository's publication succeeds.
type Publication struct {
	Plan               *Plan
	SnapshotID         string
	BackupRepositories map[string]bool
	PruneKeys          []string
	Logf               func(format string, args ...any)
}

// Publication plans snapshots and retention without writing to the bucket.
func (p *Plan) Publication(ctx context.Context, store Store, retain int, now time.Time) (*Publication, error) {
	if retain < 1 {
		return nil, errors.New("snapshot retention must be at least 1")
	}
	publication := &Publication{
		Plan:               p,
		SnapshotID:         now.UTC().Format(snapshotTimeLayout),
		BackupRepositories: make(map[string]bool),
	}
	if !p.Changed() {
		return publication, nil
	}
	keys, err := store.ListSnapshots(ctx)
	if err != nil {
		return nil, err
	}
	for _, repo := range p.Repositories {
		if len(repo.ChangedMetadata) == 0 {
			continue
		}
		publication.BackupRepositories[repo.Snapshot.Repository] = backupConsistent(repo)
		groups := make(map[string][]string)
		complete := make(map[string]struct{})
		stamped := make(map[string]time.Time)
		for _, key := range keys {
			parts := strings.SplitN(key, "/", 4)
			if len(parts) != 4 ||
				parts[0] != snapshotsDir ||
				parts[2] != repo.Snapshot.Repository ||
				validPath(key) != nil {
				continue
			}
			stamp, err := time.Parse(snapshotTimeLayout, parts[1])
			if err != nil {
				continue
			}
			stamped[parts[1]] = stamp
			groups[parts[1]] = append(groups[parts[1]], key)
			if parts[3] == snapshotComplete {
				complete[parts[1]] = struct{}{}
			}
		}
		// Reserve a slot for the backup this publication is about to make.
		if publication.BackupRepositories[repo.Snapshot.Repository] {
			complete[publication.SnapshotID] = struct{}{}
		}
		stamps := slices.Sorted(maps.Keys(complete))
		for _, stamp := range stamps[:max(0, len(stamps)-retain)] {
			publication.PruneKeys = append(publication.PruneKeys, groups[stamp]...)
		}
		// A failed backup never gets its _complete object, so retention,
		// which counts only complete backups, would otherwise keep it forever.
		for stamp, keys := range groups {
			if _, done := complete[stamp]; !done && stamped[stamp].Before(now.Add(-abandonedSnapshotAge)) {
				publication.PruneKeys = append(publication.PruneKeys, keys...)
			}
		}
	}
	slices.Sort(publication.PruneKeys)
	return publication, nil
}

// Apply uploads every new package before touching any repository metadata.
// A package put may be resumed after interruption; metadata conflicts stop the
// run so a new plan can be built from the bucket's current state.
func (p *Publication) Apply(ctx context.Context, store Store) error {
	for _, key := range p.PruneKeys {
		if !strings.HasPrefix(key, snapshotsPrefix) || validPath(key) != nil {
			return fmt.Errorf("refusing to prune non-snapshot key %q", key)
		}
	}
	for _, file := range p.Plan.NewPackages {
		body, err := os.Open(file.Filename)
		if err != nil {
			return err
		}
		err = store.Put(ctx, file.Key(), body, PutOptions{IfAbsent: true, SHA256: file.Package.SHA256, ContentType: contentType(file.Package.Path)})
		closeErr := body.Close()
		if errors.Is(err, ErrPrecondition) {
			existing, headErr := store.Head(ctx, file.Key())
			if headErr != nil {
				return headErr
			}
			if existing.SHA256 != file.Package.SHA256 || existing.Size != file.Package.Size {
				return fmt.Errorf("immutable package already exists with different or missing SHA256 metadata: %s", file.Key())
			}
			err = nil
		}
		if err := errors.Join(err, closeErr); err != nil {
			return err
		}
		p.log("package ready: %s", file.Key())
	}
	for _, repo := range p.Plan.Repositories {
		if len(repo.ChangedMetadata) == 0 {
			continue
		}
		prefix := repo.Snapshot.Repository + "/"
		if p.BackupRepositories[repo.Snapshot.Repository] {
			backup := snapshotsPrefix + p.SnapshotID + "/" + prefix
			for _, name := range slices.Sorted(maps.Keys(repo.Current)) {
				if err := putMetadata(ctx, store, backup+name, repo.Current[name].Data, PutOptions{IfAbsent: true, ContentType: contentType(name)}); err != nil {
					return err
				}
			}
			if err := putMetadata(ctx, store, backup+snapshotComplete, []byte("metadata backup complete\n"), PutOptions{IfAbsent: true, ContentType: "text/plain"}); err != nil {
				return err
			}
			p.log("snapshot ready: %s", backup)
		}
		for _, name := range metadataOrder(repo.Snapshot.Metadata) {
			if !slices.Contains(repo.ChangedMetadata, name) {
				continue
			}
			options := PutOptions{IfAbsent: true, ContentType: contentType(name), CacheControl: metadataCacheControl}
			if old, exists := repo.Current[name]; exists {
				options.IfAbsent, options.IfMatch = false, old.ETag
			}
			if err := putMetadata(ctx, store, prefix+name, repo.Snapshot.Metadata[name], options); err != nil {
				return fmt.Errorf("publishing metadata %s%s (rerun after a conflict): %w", prefix, name, err)
			}
			p.log("metadata published: %s%s", prefix, name)
		}
	}
	for _, key := range p.PruneKeys {
		if err := store.DeleteSnapshot(ctx, key); err != nil {
			return err
		}
		p.log("snapshot object pruned: %s", key)
	}
	return nil
}

// metadataCacheControl makes CDN caches revalidate live repository metadata
// on every request. Most of it keeps the same name across releases, and
// Cloudflare caches some of it by extension, such as Packages.gz, for hours
// when the object sets no Cache-Control. A cached index that no longer matches
// the freshly signed InRelease makes apt update fail.
const metadataCacheControl = "no-cache"

// putMetadata makes a conditional metadata put that tolerates its own retry.
// When a put commits but its response is lost, the SDK sends it again, and the
// condition then fails against the object the first attempt wrote. An object
// that already holds exactly these bytes is that write, not a conflict.
func putMetadata(ctx context.Context, store Store, key string, data []byte, options PutOptions) error {
	err := store.Put(ctx, key, bytes.NewReader(data), options)
	if !errors.Is(err, ErrPrecondition) {
		return err
	}
	existing, getErr := store.Get(ctx, key)
	if getErr == nil && bytes.Equal(existing.Data, data) {
		return nil
	}
	return err
}

func (p *Publication) log(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

func metadataOrder(metadata map[string][]byte) []string {
	if _, deb := metadata["Packages"]; deb {
		return []string{"Release.key", "Packages.gz", "Packages", "Release", "Release.gpg", "InRelease"}
	}
	order := []string{"repodata/repomd.xml.key"}
	for _, name := range slices.Sorted(maps.Keys(metadata)) {
		if strings.HasPrefix(name, "repodata/") && strings.HasSuffix(name, ".xml.gz") {
			order = append(order, name)
		}
	}
	return append(order, "repodata/repomd.xml", "repodata/repomd.xml.asc", rpmRepoFilename)
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".deb":
		return "application/vnd.debian.binary-package"
	case ".rpm":
		return "application/x-rpm"
	case ".gz":
		return "application/gzip"
	case ".xml":
		return "application/xml"
	case ".key":
		return "application/pgp-keys"
	case ".asc", ".gpg":
		return "application/pgp-signature"
	default:
		return "text/plain"
	}
}
