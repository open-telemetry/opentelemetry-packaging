// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/stretchr/testify/require"
)

// TestSyncDryRunAndUnchangedRerun checks that dry runs never write and a second unchanged publication performs no writes or snapshot listing.
func TestSyncDryRunAndUnchangedRerun(t *testing.T) {
	for _, repo := range []string{"debian", "rpm"} {
		for _, dryRun := range []bool{true, false} {
			t.Run(repo+"/dry="+map[bool]string{true: "true", false: "false"}[dryRun], func(t *testing.T) {
				pkg := planPackage(repo, "1", "package")
				snapshot := planSnapshot(t, repo, pkg)
				files := repositoryFiles(repo, snapshot.Metadata)
				files["/"+repo+"/"+pkg.Path] = []byte("package")
				origin := serveFiles(t, files)
				source := sourceForTest(t, origin.URL, origin.URL)
				keyName := "Release.key"
				if repo == "rpm" {
					keyName = "repodata/repomd.xml.key"
				}
				keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(snapshot.Metadata[keyName]))
				require.NoError(t, err)
				source.fingerprint = hex.EncodeToString(keys[0].PrimaryKey.Fingerprint)
				store := storeForSnapshots()
				options := SyncOptions{Repositories: []string{repo}, BaseURL: "https://packages.example.org", Snapshots: 2, DryRun: dryRun}
				result, err := Sync(t.Context(), source, store, options)
				require.NoError(t, err)
				require.Equal(t, 1, result.Packages)
				if dryRun {
					require.Empty(t, store.events, "dry runs perform no puts, heads, or deletes")
					require.Empty(t, store.objects)
					return
				}
				require.NotEmpty(t, store.events)
				if repo == "rpm" {
					require.Contains(t, string(store.objects["rpm/opentelemetry.repo"].Data), "repo_gpgcheck=1")
				}
				writes, lists := len(store.events), store.lists
				result, err = Sync(t.Context(), source, store, options)
				require.NoError(t, err)
				require.Zero(t, result.Packages)
				require.Zero(t, result.Metadata)
				require.Equal(t, writes, len(store.events))
				require.Equal(t, lists, store.lists, "unchanged runs do not list or prune backups")
			})
		}
	}
}

// TestSyncWaitsForEveryRepository checks that one changed repository does not end the publication wait while another still lags.
func TestSyncWaitsForEveryRepository(t *testing.T) {
	key := testKey(t)
	old := debFixture(t, key)
	newFiles := debFixture(t, key)
	newFiles["Release"] = append([]byte("Label: newly published\n"), newFiles["Release"]...)
	signRelease(t, key, newFiles)
	var polls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/debian/InRelease" {
			polls.Add(1)
		}
		files := newFiles
		if strings.HasPrefix(r.URL.Path, "/ubuntu/") && polls.Load() < 2 {
			files = old
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		_, _ = w.Write(files[name])
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots(&Snapshot{Repository: "debian", Metadata: old}, &Snapshot{Repository: "ubuntu", Metadata: old})
	_, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian", "ubuntu"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: time.Second, PollInterval: time.Millisecond,
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, polls.Load(), int32(2), "one changed repository must not end the wait")
	require.Equal(t, newFiles["InRelease"], store.objects["ubuntu/InRelease"].Data)
}

// TestSyncWaitWithNoReleaseIsSuccessful checks that an unchanged, verified origin succeeds without writes after the publication window.
func TestSyncWaitWithNoReleaseIsSuccessful(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	origin := serveFiles(t, repositoryFiles("debian", files))
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots(&Snapshot{Repository: "debian", Metadata: files})
	result, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: 300 * time.Millisecond, PollInterval: time.Second,
	})
	require.NoError(t, err)
	require.Zero(t, result.Metadata)
	require.Empty(t, store.events)
}

// TestSyncWaitToleratesOriginLag checks that the publication wait retries a temporary origin 404 before syncing.
func TestSyncWaitToleratesOriginLag(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	paths := repositoryFiles("debian", files)
	paths["/debian/amd64/example_1.0-1.1_amd64.deb"] = []byte("package")
	var first atomic.Bool
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !first.Swap(true) {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(paths[r.URL.Path])
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots()
	result, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: time.Second, PollInterval: time.Millisecond,
	})
	require.NoError(t, err)
	require.Equal(t, 1, result.Packages)
}

// TestSyncVerificationFailureNeverWrites checks that a failed metadata signature prevents every bucket write.
func TestSyncVerificationFailureNeverWrites(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	files["Release.gpg"] = []byte("invalid detached signature")
	origin := serveFiles(t, repositoryFiles("debian", files))
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots()
	_, err := Sync(t.Context(), source, store, SyncOptions{Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2})
	require.Error(t, err)
	require.Empty(t, store.events)
	require.Empty(t, store.objects)
}
