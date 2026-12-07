// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type memoryReader struct {
	objects map[string]Object
	reads   map[string]int
	err     error
}

func (r *memoryReader) Get(ctx context.Context, key string) (Object, error) {
	r.reads[key]++
	if strings.HasSuffix(key, ".deb") || strings.HasSuffix(key, ".rpm") {
		return Object{}, fmt.Errorf("unexpected package request: %s", key)
	}
	if r.err != nil {
		return Object{}, r.err
	}
	if err := ctx.Err(); err != nil {
		return Object{}, err
	}
	object, exists := r.objects[key]
	if !exists {
		return Object{}, fmt.Errorf("%s: %w", key, ErrObjectNotFound)
	}
	return object, nil
}

func bucketForSnapshots(snapshots ...*Snapshot) *memoryReader {
	r := &memoryReader{objects: make(map[string]Object), reads: make(map[string]int)}
	for _, snapshot := range snapshots {
		for name, data := range snapshot.Metadata {
			r.objects[snapshot.Repository+"/"+name] = Object{Data: data, ETag: fmt.Sprintf("\"%x\"", sha256.Sum256(data))}
		}
	}
	return r
}

func planPackage(repo, revision, body string) Package {
	directory, extension := "amd64", ".deb"
	if repo == "rpm" {
		directory, extension = "x86_64", ".rpm"
	}
	return Package{Path: directory + "/example-" + revision + extension, Size: int64(len(body)), SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
}

// Build signed metadata and feed it through the origin verifier, so planner
// tests exercise the same snapshot format as a real sync.
func planSnapshot(t *testing.T, repo string, packages ...Package) *Snapshot {
	t.Helper()
	key := testKey(t)
	files := debFixture(t, key)
	if repo != "rpm" {
		var entries strings.Builder
		for _, pkg := range packages {
			fmt.Fprintf(&entries, "Package: example\nFilename: %s\nSize: %d\nSHA256: %s\n\n", pkg.Path, pkg.Size, pkg.SHA256)
		}
		files["Packages"] = []byte(entries.String())
		files["Packages.gz"] = compressed(t, entries.String())
		files["Release"] = []byte(fmt.Sprintf("SHA256:\n %x %d Packages\n %x %d Packages.gz\n", sha256.Sum256(files["Packages"]), len(files["Packages"]), sha256.Sum256(files["Packages.gz"]), len(files["Packages.gz"])))
		signRelease(t, key, files)
	} else {
		files = rpmFixture(t, key)
		var entries strings.Builder
		for _, pkg := range packages {
			fmt.Fprintf(&entries, `<package type="rpm"><arch>x86_64</arch><checksum type="sha256">%s</checksum><size package="%d"/><location href="%s"/></package>`, pkg.SHA256, pkg.Size, pkg.Path)
		}
		primary := compressed(t, fmt.Sprintf(`<metadata xmlns="http://linux.duke.edu/metadata/common" packages="%d">%s</metadata>`, len(packages), entries.String()))
		var index rpmIndex
		require.NoError(t, xml.Unmarshal(files["repodata/repomd.xml"], &index))
		for i := range index.Data {
			item := &index.Data[i]
			if item.Type == "primary" {
				delete(files, item.Location.Href)
				item.Checksum.Value = fmt.Sprintf("%x", sha256.Sum256(primary))
				item.Size = new(int64(len(primary)))
				item.Location.Href = "repodata/" + item.Checksum.Value + "-primary.xml.gz"
				files[item.Location.Href] = primary
			}
		}
		var err error
		files["repodata/repomd.xml"], err = xml.Marshal(index)
		require.NoError(t, err)
		files["repodata/repomd.xml.asc"] = signature(t, key, files["repodata/repomd.xml"])
	}
	server := serveFiles(t, repositoryFiles(repo, files))
	source := sourceForTest(t, server.URL, server.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	fetch := source.FetchDEB
	if repo == "rpm" {
		fetch = source.FetchRPM
	}
	snapshot, err := fetch(t.Context(), repo)
	require.NoError(t, err)
	return snapshot
}

// TestPrepareUnchanged checks that unchanged inventories need no package downloads or package-object requests.
func TestPrepareUnchanged(t *testing.T) {
	for _, repo := range []string{"debian", "ubuntu", "rpm"} {
		t.Run(repo, func(t *testing.T) {
			snapshot := planSnapshot(t, repo, planPackage(repo, "1", "package"))
			bucket := bucketForSnapshots(snapshot)
			origin := serveFiles(t, nil) // Any origin request fails the test.
			source := sourceForTest(t, origin.URL, origin.URL)
			plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{snapshot}, filepath.Join(t.TempDir(), "absent"))
			require.NoError(t, err)
			defer plan.Close()
			require.False(t, plan.Changed())
			require.Empty(t, plan.NewPackages)
			require.Empty(t, plan.directory, "unchanged runs need no download directory")
			require.Empty(t, plan.Repositories[0].ChangedMetadata)
			require.Empty(t, plan.Repositories[0].RemovedPackages)
			for name, count := range bucket.reads {
				require.Equal(t, 1, count, name)
			}
			require.Len(t, plan.Repositories[0].Current, len(snapshot.Metadata))
			for name, object := range plan.Repositories[0].Current {
				require.Equal(t, bucket.objects[repo+"/"+name], object, "retain original bytes and ETags")
			}
		})
	}
}

// TestPrepareRejectsInvalidPackageExtension checks that missing, unsupported, or mismatched formats fail before bucket or package requests.
func TestPrepareRejectsInvalidPackageExtension(t *testing.T) {
	tests := []struct {
		name      string
		extension string
	}{
		{
			name:      "missing",
			extension: "",
		},
		{
			name:      "unsupported",
			extension: ".zip",
		},
		{
			name:      "metadata mismatch",
			extension: ".rpm",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
			snapshot.PackageExtension = tt.extension
			bucket := bucketForSnapshots()
			origin := serveFiles(t, nil)
			source := sourceForTest(t, origin.URL, origin.URL)
			plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{snapshot}, t.TempDir())
			require.ErrorContains(t, err, "snapshot package extension")
			require.Nil(t, plan)
			require.Empty(t, bucket.reads)
		})
	}
}

// TestPrepareOnlyNewPackages checks that preparation downloads only newly listed packages and retains unlisted ones.
func TestPrepareOnlyNewPackages(t *testing.T) {
	var previous, next []*Snapshot
	files := make(map[string][]byte)
	for _, repo := range []string{"rpm", "ubuntu", "debian"} {
		retained := planPackage(repo, "1", "old")
		removed := planPackage(repo, "0", "unlisted")
		added := planPackage(repo, "2", "new package")
		previous = append(previous, planSnapshot(t, repo, retained, removed))
		next = append(next, planSnapshot(t, repo, retained, added))
		files["/"+repo+"/"+added.Path] = []byte("new package")
	}
	bucket := bucketForSnapshots(previous...)
	bucket.objects["rpm/opentelemetry.repo"] = Object{Data: []byte("old repo file"), ETag: "\"repo-etag\""}
	origin := serveFiles(t, files)
	source := sourceForTest(t, origin.URL, origin.URL)
	parent := t.TempDir()
	marker := filepath.Join(parent, "keep")
	require.NoError(t, os.WriteFile(marker, []byte("keep"), 0o600))
	plan, err := source.Prepare(t.Context(), bucket, next, parent)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, plan.Close()) })
	require.True(t, plan.Changed())
	require.Len(t, plan.NewPackages, 3)
	for i, repo := range []string{"debian", "rpm", "ubuntu"} {
		entry := plan.Repositories[i]
		require.Equal(t, repo, entry.Snapshot.Repository)
		require.Equal(t, []Package{planPackage(repo, "0", "unlisted")}, entry.RemovedPackages)
		require.NotEmpty(t, entry.ChangedMetadata)
		require.True(t, slices.IsSorted(entry.ChangedMetadata))
		file := plan.NewPackages[i]
		require.Equal(t, repo+"/"+planPackage(repo, "2", "new package").Path, file.Key())
		body, err := os.ReadFile(file.Filename)
		require.NoError(t, err)
		require.Equal(t, []byte("new package"), body)
	}
	// Keep old content-addressed indexes for a complete metadata backup.
	for name, data := range previous[0].Metadata {
		require.Equal(t, data, plan.Repositories[1].Current[name].Data)
	}
	require.Equal(t, "\"repo-etag\"", plan.Repositories[1].Current["opentelemetry.repo"].ETag)
	for name, count := range bucket.reads {
		require.Equal(t, 1, count, name)
	}
	directory := plan.directory
	require.NoError(t, plan.Close())
	require.NoDirExists(t, directory)
	require.FileExists(t, marker, "cleanup must preserve the caller's files")
}

// TestPrepareRejectsConflictsBeforeDownloads checks all repositories for changed content at an existing package path before downloading anything.
func TestPrepareRejectsConflictsBeforeDownloads(t *testing.T) {
	for _, repo := range []string{"debian", "rpm"} {
		for _, changed := range []string{"checksum", "size"} {
			t.Run(repo+"/"+changed, func(t *testing.T) {
				pkg := planPackage(repo, "1", "package")
				old := planSnapshot(t, repo, pkg)
				if changed == "checksum" {
					pkg.SHA256 = strings.Repeat("f", 64)
				} else {
					pkg.Size++
				}
				next := planSnapshot(t, repo, pkg)
				// A candidate in another repository must not start downloading
				// before this repository's immutable-name conflict is found.
				other := planSnapshot(t, "other", planPackage("other", "new", "new"))
				bucket := bucketForSnapshots(old)
				origin := serveFiles(t, nil)
				source := sourceForTest(t, origin.URL, origin.URL)
				parent := t.TempDir()
				plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{other, next}, parent)
				require.ErrorContains(t, err, "immutable package changed: "+repo+"/"+pkg.Path)
				require.Nil(t, plan)
				entries, err := os.ReadDir(parent)
				require.NoError(t, err)
				require.Empty(t, entries)
			})
		}
	}
}

// TestPrepareMetadataOnlyChange checks that metadata changes can be planned without new package downloads.
func TestPrepareMetadataOnlyChange(t *testing.T) {
	snapshot := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	bucket := bucketForSnapshots(snapshot)
	bucket.objects["debian/Release.key"] = Object{Data: []byte("previous key export"), ETag: "\"key-etag\""}
	origin := serveFiles(t, nil)
	source := sourceForTest(t, origin.URL, origin.URL)
	plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{snapshot}, t.TempDir())
	require.NoError(t, err)
	defer plan.Close()
	require.True(t, plan.Changed())
	require.Empty(t, plan.NewPackages)
	require.Equal(t, []string{"Release.key"}, plan.Repositories[0].ChangedMetadata)
	require.Equal(t, "\"key-etag\"", plan.Repositories[0].Current["Release.key"].ETag)
}

// TestPrepareRejectsUnreadableCurrentState rejects missing, corrupt, or unreadable current indexes rather than treating the repository as empty.
func TestPrepareRejectsUnreadableCurrentState(t *testing.T) {
	tests := []struct {
		name       string
		repository string
		mutate     func(*testing.T, *memoryReader, *Snapshot)
	}{
		{
			name:       "permission denied",
			repository: "debian",
			mutate: func(_ *testing.T, bucket *memoryReader, _ *Snapshot) {
				bucket.err = errors.New("permission denied")
			},
		},
		{
			name:       "missing ETag",
			repository: "debian",
			mutate: func(_ *testing.T, bucket *memoryReader, snapshot *Snapshot) {
				bucket.objects["debian/InRelease"] = Object{Data: snapshot.Metadata["InRelease"]}
			},
		},
		{
			name:       "malformed DEB index",
			repository: "debian",
			mutate: func(_ *testing.T, bucket *memoryReader, _ *Snapshot) {
				bucket.objects["debian/Packages"] = Object{
					Data: []byte("Filename: broken.deb\nSize: invalid\n\n"),
					ETag: "etag",
				}
			},
		},
		{
			name:       "missing DEB index",
			repository: "debian",
			mutate: func(_ *testing.T, bucket *memoryReader, _ *Snapshot) {
				delete(bucket.objects, "debian/Packages")
			},
		},
		{
			name:       "malformed repomd",
			repository: "rpm",
			mutate: func(_ *testing.T, bucket *memoryReader, _ *Snapshot) {
				bucket.objects["rpm/repodata/repomd.xml"] = Object{
					Data: []byte("<broken/>"),
					ETag: "etag",
				}
			},
		},
		{
			name:       "missing RPM index",
			repository: "rpm",
			mutate: func(t *testing.T, bucket *memoryReader, snapshot *Snapshot) {
				name := fixtureIndex(t, snapshot.Metadata, "-primary.xml.gz")
				delete(bucket.objects, "rpm/"+name)
			},
		},
		{
			name:       "corrupt RPM index",
			repository: "rpm",
			mutate: func(t *testing.T, bucket *memoryReader, snapshot *Snapshot) {
				name := fixtureIndex(t, snapshot.Metadata, "-primary.xml.gz")
				bucket.objects["rpm/"+name] = Object{
					Data: []byte("corrupt"),
					ETag: "etag",
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := planSnapshot(t, tt.repository, planPackage(tt.repository, "1", "package"))
			bucket := bucketForSnapshots(snapshot)
			tt.mutate(t, bucket, snapshot)
			origin := serveFiles(t, nil)
			source := sourceForTest(t, origin.URL, origin.URL)
			plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{snapshot}, t.TempDir())
			require.Error(t, err)
			require.Nil(t, plan)
		})
	}
}

// TestPrepareFailedDownloadCleansUp checks that a failed package download removes temporary staging files.
func TestPrepareFailedDownloadCleansUp(t *testing.T) {
	first := planPackage("debian", "1", "valid")
	second := planPackage("debian", "2", "valid")
	snapshot := planSnapshot(t, "debian", first, second)
	origin := serveFiles(t, map[string][]byte{"/debian/" + first.Path: []byte("valid"), "/debian/" + second.Path: []byte("wrong")})
	source := sourceForTest(t, origin.URL, origin.URL)
	parent := t.TempDir()
	plan, err := source.Prepare(t.Context(), bucketForSnapshots(), []*Snapshot{snapshot}, parent)
	require.ErrorContains(t, err, "SHA256 mismatch")
	require.Nil(t, plan)
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries, "remove verified and partial downloads when any package fails")
}

// TestPrepareCancellation checks that an already-cancelled preparation leaves no staging directory.
func TestPrepareCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	bucket := bucketForSnapshots()
	source := sourceForTest(t, "https://example.org", "https://example.org")
	plan, err := source.Prepare(ctx, bucket, []*Snapshot{{Repository: "debian"}}, t.TempDir())
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, plan)
	require.Empty(t, bucket.reads)
}

// TestPrepareFirstSync checks that an empty bucket stages every package and plans all repository metadata.
func TestPrepareFirstSync(t *testing.T) {
	for _, repo := range []string{"debian", "rpm"} {
		t.Run(repo, func(t *testing.T) {
			pkg := planPackage(repo, "1", "package")
			snapshot := planSnapshot(t, repo, pkg)
			bucket := bucketForSnapshots()
			origin := serveFiles(t, map[string][]byte{"/" + repo + "/" + pkg.Path: []byte("package")})
			source := sourceForTest(t, origin.URL, origin.URL)
			plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{snapshot}, t.TempDir())
			require.NoError(t, err)
			defer plan.Close()
			require.True(t, plan.Changed())
			require.Len(t, plan.NewPackages, 1)
			require.Empty(t, plan.Repositories[0].Current)
			require.Len(t, plan.Repositories[0].ChangedMetadata, len(snapshot.Metadata))
			for name, count := range bucket.reads {
				require.Equal(t, 1, count, "read missing objects only once: %s", name)
			}
		})
	}
}

// TestPrepareCancellationDuringDownload checks that cancellation during a package download removes the staging directory.
func TestPrepareCancellationDuringDownload(t *testing.T) {
	snapshot := planSnapshot(t, "debian", planPackage("debian", "1", "package"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		fmt.Fprint(w, "partial")
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	parent := t.TempDir()
	plan, err := source.Prepare(ctx, bucketForSnapshots(), []*Snapshot{snapshot}, parent)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, plan)
	entries, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// TestPrepareRejectsOlderOrigin checks that a validly signed but older origin snapshot cannot replace newer bucket metadata.
func TestPrepareRejectsOlderOrigin(t *testing.T) {
	older, newer := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	stamp := func(snapshot *Snapshot, when time.Time) {
		if snapshot.PackageExtension == ".rpm" {
			revision := fmt.Sprintf("<revision>%d</revision><data", when.Unix())
			snapshot.Metadata["repodata/repomd.xml"] = bytes.Replace(snapshot.Metadata["repodata/repomd.xml"], []byte("<data"), []byte(revision), 1)
			return
		}
		// OBS writes an asctime date without a zone.
		snapshot.Metadata["Release"] = append([]byte("Date: "+when.Format(time.ANSIC)+"\n"), snapshot.Metadata["Release"]...)
	}
	for _, repo := range []string{"debian", "rpm"} {
		t.Run(repo, func(t *testing.T) {
			mirrored := planSnapshot(t, repo, planPackage(repo, "2", "new"))
			stamp(mirrored, newer)
			bucket := bucketForSnapshots(mirrored)
			origin := planSnapshot(t, repo, planPackage(repo, "1", "old"))
			stamp(origin, older)
			source := sourceForTest(t, "https://origin.example.org", "https://origin.example.org")
			_, err := source.Prepare(t.Context(), bucket, []*Snapshot{origin}, t.TempDir())
			require.ErrorContains(t, err, "older than the mirror's")

			// The same metadata generated later is an ordinary update.
			origin = planSnapshot(t, repo, planPackage(repo, "2", "new"))
			stamp(origin, newer.Add(time.Hour))
			plan, err := source.Prepare(t.Context(), bucket, []*Snapshot{origin}, t.TempDir())
			require.NoError(t, err)
			require.NoError(t, plan.Close())
		})
	}
}
