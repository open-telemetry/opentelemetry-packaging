// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type memoryStore struct {
	*memoryReader
	hashes     map[string]string
	events     []string
	conditions map[string]PutOptions
	failKey    string
	lostKeys   map[string]bool
	lists      int
}

func storeForSnapshots(snapshots ...*Snapshot) *memoryStore {
	return &memoryStore{memoryReader: bucketForSnapshots(snapshots...), hashes: make(map[string]string), conditions: make(map[string]PutOptions)}
}

func (s *memoryStore) Put(ctx context.Context, key string, r io.ReadSeeker, options PutOptions) error {
	s.events = append(s.events, "put "+key)
	s.conditions[key] = options
	if key == s.failKey {
		return errors.New("injected put failure")
	}
	old, exists := s.objects[key]
	if (options.IfAbsent && exists) || (options.IfMatch != "" && (!exists || options.IfMatch != old.ETag)) {
		return ErrPrecondition
	}
	if !options.IfAbsent && options.IfMatch == "" {
		return errors.New("unconditional put")
	}
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	s.objects[key] = Object{Data: body, ETag: fmt.Sprintf("\"%x\"", sha256.Sum256(body))}
	s.hashes[key] = options.SHA256
	if s.lostKeys[key] {
		// The write committed, but its response was lost and the SDK's
		// retry failed its condition against the object it just wrote.
		return ErrPrecondition
	}
	return nil
}

func (s *memoryStore) Head(ctx context.Context, key string) (PackageInfo, error) {
	s.events = append(s.events, "head "+key)
	object, exists := s.objects[key]
	if !exists {
		return PackageInfo{}, ErrObjectNotFound
	}
	return PackageInfo{Size: int64(len(object.Data)), SHA256: s.hashes[key]}, nil
}

func (s *memoryStore) ListSnapshots(context.Context) ([]string, error) {
	s.lists++
	var keys []string
	for key := range s.objects {
		if strings.HasPrefix(key, "_snapshots/") {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (s *memoryStore) DeleteSnapshot(ctx context.Context, key string) error {
	if !strings.HasPrefix(key, "_snapshots/") {
		return errors.New("unsafe delete")
	}
	s.events = append(s.events, "delete "+key)
	delete(s.objects, key)
	return nil
}

func publicationForTest(t *testing.T, store *memoryStore, next ...*Snapshot) *Publication {
	t.Helper()
	files := make(map[string][]byte)
	for _, snapshot := range next {
		for name := range snapshot.Packages {
			files["/"+snapshot.Repository+"/"+name] = []byte("package")
		}
	}
	origin := serveFiles(t, files)
	source := sourceForTest(t, origin.URL, origin.URL)
	plan, err := source.Prepare(t.Context(), store, next, t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, plan.Close()) })
	publication, err := plan.Publication(t.Context(), store, 2, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	return publication
}

// TestPublishOrder checks that every package uploads before backups and live metadata, with completed backups preceding ordered metadata updates.
func TestPublishOrder(t *testing.T) {
	var old, next []*Snapshot
	for _, repo := range []string{"debian", "ubuntu", "rpm"} {
		previous := planPackage(repo, "1", "package")
		added := planPackage(repo, "2", "package")
		old = append(old, planSnapshot(t, repo, previous))
		next = append(next, planSnapshot(t, repo, previous, added))
	}
	next[2].Metadata["opentelemetry.repo"] = []byte("generated repo file")
	store := storeForSnapshots(old...)
	p := publicationForTest(t, store, next...)
	require.NoError(t, p.Apply(t.Context(), store))
	require.Len(t, p.Plan.NewPackages, 3)
	for i, file := range p.Plan.NewPackages {
		require.Equal(t, "put "+file.Key(), store.events[i], "all packages precede all metadata and backups")
		require.Equal(t, file.Package.SHA256, store.hashes[file.Key()])
		require.True(t, store.conditions[file.Key()].IfAbsent)
		require.Empty(t, store.conditions[file.Key()].CacheControl, "packages are immutable")
	}
	for _, repo := range p.Plan.Repositories {
		name := repo.Snapshot.Repository
		var live []string
		for _, event := range store.events {
			if strings.HasPrefix(event, "put "+name+"/") && !strings.HasSuffix(event, ".deb") && !strings.HasSuffix(event, ".rpm") {
				live = append(live, strings.TrimPrefix(event, "put "+name+"/"))
			}
		}
		var expected []string
		for _, file := range metadataOrder(repo.Snapshot.Metadata) {
			if slices.Contains(repo.ChangedMetadata, file) {
				expected = append(expected, file)
			}
		}
		require.Equal(t, expected, live)
		for _, file := range live {
			require.Equal(t, "no-cache", store.conditions[name+"/"+file].CacheControl, "live metadata %s/%s", name, file)
		}
		marker := "_snapshots/" + p.SnapshotID + "/" + name + "/" + snapshotComplete
		require.Less(t, slices.Index(store.events, "put "+marker), slices.Index(store.events, "put "+name+"/"+live[0]))
		for file, old := range repo.Current {
			backup := "_snapshots/" + p.SnapshotID + "/" + name + "/" + file
			require.Equal(t, old.Data, store.objects[backup].Data)
			require.Empty(t, store.conditions[backup].CacheControl, "backups are not served")
		}
	}
}

// TestPublishResumesConditionalPackagePut reuses an existing package only when its stored SHA256 and size match the planned upload.
func TestPublishResumesConditionalPackagePut(t *testing.T) {
	pkg := planPackage("debian", "1", "package")
	tests := []struct {
		name      string
		hash      string
		wantError bool
	}{
		{
			name: "matching hash",
			hash: pkg.SHA256,
		},
		{
			name:      "different hash",
			hash:      strings.Repeat("f", 64),
			wantError: true,
		},
		{
			name:      "missing hash",
			wantError: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := planSnapshot(t, "debian", pkg)
			store := storeForSnapshots()
			key := "debian/" + pkg.Path
			store.objects[key] = Object{Data: []byte("package"), ETag: "old"}
			store.hashes[key] = tt.hash
			p := publicationForTest(t, store, snapshot)
			err := p.Apply(t.Context(), store)
			require.Equal(t, []string{"put " + key, "head " + key}, store.events[:2])
			require.Equal(t, tt.wantError, err != nil)
			_, published := store.objects["debian/InRelease"]
			require.Equal(t, !tt.wantError, published)
			if tt.wantError {
				require.ErrorContains(t, err, "immutable package already exists")
				require.Len(t, store.events, 2, "no metadata writes after an orphan package conflict")
			}
			require.Equal(t, []byte("package"), store.objects[key].Data)
		})
	}
}

// TestPublishStopsOnConcurrentMetadataChange checks that an ETag conflict preserves the concurrent object and stops publication before pruning.
func TestPublishStopsOnConcurrentMetadataChange(t *testing.T) {
	old := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	next := planSnapshot(t, "debian", planPackage("debian", "1", "package"), planPackage("debian", "2", "package"))
	store := storeForSnapshots(old)
	p := publicationForTest(t, store, next)
	store.objects["debian/Release.key"] = Object{Data: []byte("another writer"), ETag: "\"concurrent-etag\""}
	require.ErrorIs(t, p.Apply(t.Context(), store), ErrPrecondition)
	require.Equal(t, []byte("another writer"), store.objects["debian/Release.key"].Data)
	require.Equal(t, old.Metadata["InRelease"], store.objects["debian/InRelease"].Data)
	for _, event := range store.events {
		require.False(t, strings.HasPrefix(event, "delete "))
	}
}

// TestPublishToleratesRetriedMetadataPut checks that a retried put failing its condition against its own committed write is not a conflict.
func TestPublishToleratesRetriedMetadataPut(t *testing.T) {
	old := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	next := planSnapshot(t, "debian", planPackage("debian", "1", "package"), planPackage("debian", "2", "package"))
	store := storeForSnapshots(old)
	p := publicationForTest(t, store, next)
	backup := "_snapshots/" + p.SnapshotID + "/debian/"
	store.lostKeys = map[string]bool{backup + "InRelease": true, backup + snapshotComplete: true, "debian/Packages": true, "debian/InRelease": true}
	require.NoError(t, p.Apply(t.Context(), store))
	require.Equal(t, next.Metadata["InRelease"], store.objects["debian/InRelease"].Data)
	require.Equal(t, old.Metadata["InRelease"], store.objects[backup+"InRelease"].Data)
}

// TestSnapshotRetentionAndSafeDeletion checks per-repository completed-backup retention and restricts pruning to snapshots after publication succeeds.
func TestSnapshotRetentionAndSafeDeletion(t *testing.T) {
	old := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	next := planSnapshot(t, "debian", planPackage("debian", "1", "package"), planPackage("debian", "2", "package"))
	store := storeForSnapshots(old)
	for day := 1; day <= 3; day++ {
		stamp := time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC).Format(snapshotTimeLayout)
		for _, repo := range []string{"debian", "ubuntu"} {
			prefix := "_snapshots/" + stamp + "/" + repo + "/"
			store.objects[prefix+"InRelease"] = Object{Data: []byte("backup"), ETag: "etag"}
			store.objects[prefix+snapshotComplete] = Object{Data: []byte("complete"), ETag: "etag"}
		}
	}
	store.objects["_snapshots/not-a-timestamp/debian/InRelease"] = Object{}
	store.objects["_snapshots/20200101T000000.000000000Z/debian/partial"] = Object{}
	store.objects["_snapshots/20261201T120000.000000000Z/debian/partial"] = Object{}
	p := publicationForTest(t, store, next)
	require.Len(t, p.PruneKeys, 5, "keep the newest existing backup and the new backup, and prune the abandoned one")
	require.Contains(t, p.PruneKeys, "_snapshots/20200101T000000.000000000Z/debian/partial")
	require.NoError(t, p.Apply(t.Context(), store))
	for _, key := range p.PruneKeys {
		require.NotContains(t, store.objects, key)
	}
	require.Contains(t, store.objects, "_snapshots/20261201T120000.000000000Z/debian/partial", "a recent incomplete backup may still be in progress")
	firstDelete := slices.IndexFunc(store.events, func(event string) bool { return strings.HasPrefix(event, "delete ") })
	lastEntry := slices.Index(store.events, "put debian/InRelease")
	require.Greater(t, firstDelete, lastEntry, "prune only after successful publication")
	p.PruneKeys = []string{"debian/Packages"}
	store.events = nil
	require.ErrorContains(t, p.Apply(t.Context(), store), "refusing to prune")
	require.Empty(t, store.events)
}

// TestIncompleteBackupDoesNotReplaceRollbackHistory checks that inconsistent live signatures are repaired without creating an invalid rollback snapshot.
func TestIncompleteBackupDoesNotReplaceRollbackHistory(t *testing.T) {
	tests := []struct {
		repository string
		signature  string
	}{
		{
			repository: "debian",
			signature:  "Release.gpg",
		},
		{
			repository: "rpm",
			signature:  "repodata/repomd.xml.asc",
		},
	}
	for _, tt := range tests {
		t.Run(tt.repository, func(t *testing.T) {
			old := planSnapshot(t, tt.repository, planPackage(tt.repository, "1", "package"))
			next := planSnapshot(t, tt.repository, planPackage(tt.repository, "1", "package"), planPackage(tt.repository, "2", "package"))
			store := storeForSnapshots(old)
			store.objects[tt.repository+"/"+tt.signature] = Object{Data: []byte("interrupted signature update"), ETag: "etag"}
			p := publicationForTest(t, store, next)
			require.False(t, p.BackupRepositories[tt.repository])
			require.NoError(t, p.Apply(t.Context(), store))
			for key := range store.objects {
				require.False(t, strings.HasPrefix(key, "_snapshots/"), key)
			}
			require.Equal(t, next.Metadata[tt.signature], store.objects[tt.repository+"/"+tt.signature].Data)
		})
	}
}

// TestFailedBackupStopsMetadataWrites checks that a backup failure leaves live metadata unchanged and never writes a completion marker.
func TestFailedBackupStopsMetadataWrites(t *testing.T) {
	old := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	next := planSnapshot(t, "debian", planPackage("debian", "1", "package"), planPackage("debian", "2", "package"))
	store := storeForSnapshots(old)
	p := publicationForTest(t, store, next)
	store.failKey = "_snapshots/" + p.SnapshotID + "/debian/Release"
	require.ErrorContains(t, p.Apply(t.Context(), store), "injected put failure")
	require.Equal(t, old.Metadata["InRelease"], store.objects["debian/InRelease"].Data)
	require.NotContains(t, store.objects, "_snapshots/"+p.SnapshotID+"/debian/"+snapshotComplete)
}

// TestPartialMetadataUpdateCanBeRepaired checks that a rerun repairs interrupted metadata publication while retaining the last valid backup.
func TestPartialMetadataUpdateCanBeRepaired(t *testing.T) {
	old := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	next := planSnapshot(t, "debian", planPackage("debian", "1", "package"), planPackage("debian", "2", "package"))
	store := storeForSnapshots(old)
	p := publicationForTest(t, store, next)
	store.failKey = "debian/Release"
	require.Error(t, p.Apply(t.Context(), store))
	require.Equal(t, next.Metadata["Packages"], store.objects["debian/Packages"].Data)
	require.Equal(t, old.Metadata["InRelease"], store.objects["debian/InRelease"].Data)
	backup := "_snapshots/" + p.SnapshotID + "/debian/"
	require.Contains(t, store.objects, backup+snapshotComplete)
	store.failKey = ""
	store.events = nil
	retry := publicationForTest(t, store, next)
	require.Empty(t, retry.Plan.NewPackages)
	require.False(t, retry.BackupRepositories["debian"], "do not back up inconsistent live metadata over a valid rollback point")
	require.NoError(t, retry.Apply(t.Context(), store))
	require.Equal(t, next.Metadata["InRelease"], store.objects["debian/InRelease"].Data)
	require.Equal(t, old.Metadata["InRelease"], store.objects[backup+"InRelease"].Data)
}

// TestRepoFile checks mirror URLs, signature-verification settings, rejected URLs, and dry-run summary output.
func TestRepoFile(t *testing.T) {
	file, err := RepoFile("https://packages.example.org/")
	require.NoError(t, err)
	require.Contains(t, string(file), "baseurl=https://packages.example.org/rpm/\n")
	require.Contains(t, string(file), "gpgkey=https://packages.example.org/rpm/repodata/repomd.xml.key\n")
	require.Contains(t, string(file), "gpgcheck=1\nrepo_gpgcheck=1\n")
	for _, bad := range []string{"", "file:///tmp/mirror", "https://user:password@example.org", "https://example.org?query=1", "https://example.org#fragment", "https://example.org/\nfoo=bar"} {
		_, err := RepoFile(bad)
		require.Error(t, err, bad)
	}
	var summary bytes.Buffer
	require.NoError(t, (Result{DryRun: true, Repositories: 3, Packages: 2}).WriteSummary(&summary))
	require.Contains(t, summary.String(), "Dry run: 3 repositories, 2 new packages")
}
