// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/obs"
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

// fakePublication reports every repository unpublished for its first polls.
type fakePublication struct {
	polls     atomic.Int32
	publishAt int32
}

func (p *fakePublication) Unpublished(_ context.Context, repositories []string) ([]string, error) {
	if p.polls.Add(1) >= p.publishAt {
		return nil, nil
	}
	pending := make([]string, len(repositories))
	for i, repo := range repositories {
		pending[i] = repo + "/x86_64 (publishing)"
	}
	return pending, nil
}

// TestSyncWaitsForPublication checks that the origin is fetched only once every repository is published, however early it already differs from the bucket.
func TestSyncWaitsForPublication(t *testing.T) {
	key := testKey(t)
	old := debFixture(t, key)
	newFiles := debFixture(t, key)
	newFiles["Release"] = append([]byte("Label: newly published\n"), newFiles["Release"]...)
	signRelease(t, key, newFiles)
	publication := &fakePublication{publishAt: 3}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publication.polls.Load() < publication.publishAt {
			t.Errorf("origin fetched before publication finished: %s", r.URL.Path)
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		_, _ = w.Write(newFiles[name])
	}))
	t.Cleanup(origin.Close)
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots(&Snapshot{Repository: "debian", Metadata: old}, &Snapshot{Repository: "ubuntu", Metadata: old})
	_, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian", "ubuntu"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: time.Second, PollInterval: time.Millisecond, Publication: publication,
	})
	require.NoError(t, err)
	require.Equal(t, int32(3), publication.polls.Load())
	require.Equal(t, newFiles["InRelease"], store.objects["debian/InRelease"].Data)
	require.Equal(t, newFiles["InRelease"], store.objects["ubuntu/InRelease"].Data)
}

// TestSyncWaitWithNoReleaseIsSuccessful checks that an unchanged, published origin succeeds without writes.
func TestSyncWaitWithNoReleaseIsSuccessful(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	origin := serveFiles(t, repositoryFiles("debian", files))
	source := sourceForTest(t, origin.URL, origin.URL)
	source.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	store := storeForSnapshots(&Snapshot{Repository: "debian", Metadata: files})
	pages, err := SitePages("https://packages.example.org", []string{"debian"})
	require.NoError(t, err)
	for key, data := range pages {
		store.objects[key] = Object{Data: data, ETag: `"` + key + `"`}
	}
	result, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: time.Minute, PollInterval: time.Second, Publication: &fakePublication{publishAt: 1},
	})
	require.NoError(t, err)
	require.Zero(t, result.Metadata)
	require.Zero(t, result.Pages)
	require.Empty(t, store.events)
}

// TestSyncWaitExpiresWithoutFetching checks that an origin still publishing at the end of the window fails the run without fetching or writing.
func TestSyncWaitExpiresWithoutFetching(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("origin fetched before publication finished: %s", r.URL.Path)
	}))
	t.Cleanup(origin.Close)
	store := storeForSnapshots()
	_, err := Sync(t.Context(), sourceForTest(t, origin.URL, origin.URL), store, SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: 20 * time.Millisecond, PollInterval: time.Millisecond, Publication: &fakePublication{publishAt: math.MaxInt32},
	})
	require.ErrorContains(t, err, "did not finish publishing within 20ms: debian/x86_64 (publishing)")
	require.Empty(t, store.events)
}

// TestSyncWaitRequiresPublicationState checks that a wait without a way to ask about publication is rejected.
func TestSyncWaitRequiresPublicationState(t *testing.T) {
	_, err := Sync(t.Context(), sourceForTest(t, "https://origin.example.org", "https://origin.example.org"), storeForSnapshots(), SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2, Wait: time.Minute,
	})
	require.ErrorContains(t, err, "publication state")
}

// TestSyncToleratesOriginLag checks that a temporary origin 404 after publication is retried before syncing.
func TestSyncToleratesOriginLag(t *testing.T) {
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
	source.Retries = 1
	store := storeForSnapshots()
	result, err := Sync(t.Context(), source, store, SyncOptions{
		Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2,
		Wait: time.Second, PollInterval: time.Millisecond, Publication: &fakePublication{publishAt: 1},
	})
	require.NoError(t, err)
	require.Equal(t, 1, result.Packages)
}

// TestOBSPublicationState checks that only published, clean repository/arch pairs of the configured repositories count as published.
func TestOBSPublicationState(t *testing.T) {
	var body atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/build/home:example:stable/_result", r.URL.Path)
		require.Equal(t, "summary", r.URL.Query().Get("view"))
		_, _ = io.WriteString(w, body.Load().(string))
	}))
	t.Cleanup(server.Close)
	client := obs.NewClient(server.URL, "user", "password")
	client.Retries = 0
	state := &OBSPublicationState{Client: client, Project: "home:example:stable"}

	body.Store(`<resultlist>
  <result repository="debian" arch="x86_64" state="published"/>
  <result repository="debian" arch="aarch64" state="published" dirty="true"/>
  <result repository="rpm" arch="x86_64" state="publishing"/>
  <result repository="other" arch="x86_64" state="broken"/>
</resultlist>`)
	pending, err := state.Unpublished(t.Context(), []string{"debian", "rpm"})
	require.NoError(t, err)
	require.Equal(t, []string{"debian/aarch64 (published, dirty)", "rpm/x86_64 (publishing)"}, pending)

	body.Store(`<resultlist>
  <result repository="debian" arch="x86_64" state="published"/>
  <result repository="rpm" arch="x86_64" state="published"/>
</resultlist>`)
	pending, err = state.Unpublished(t.Context(), []string{"debian", "rpm"})
	require.NoError(t, err)
	require.Empty(t, pending)

	_, err = state.Unpublished(t.Context(), []string{"debian", "ubuntu"})
	require.ErrorContains(t, err, `no repository "ubuntu"`)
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
