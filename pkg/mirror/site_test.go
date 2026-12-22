// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/stretchr/testify/require"
)

// TestSitePagesRenderTargetedInstructions checks that the overview page covers every repository and each repository page only its own.
func TestSitePagesRenderTargetedInstructions(t *testing.T) {
	pages, err := SitePages("https://packages.example.org/", []string{"debian", "ubuntu", "rpm"})
	require.NoError(t, err)
	require.Equal(t, []string{"debian/index.html", "index.html", "rpm/index.html", "ubuntu/index.html"}, slices.Sorted(maps.Keys(pages)))

	debianKey := "curl -fsSL https://packages.example.org/debian/Release.key"
	ubuntuKey := "curl -fsSL https://packages.example.org/ubuntu/Release.key"
	repoFile := "https://packages.example.org/rpm/opentelemetry.repo"

	index := string(pages["index.html"])
	for _, want := range []string{debianKey, ubuntuKey, repoFile, "support Debian 12 and newer, Ubuntu 22.04 and newer, and Fedora and RHEL-compatible distributions (EL 9 and newer), on", "sudo apt install opentelemetry", "sudo dnf install opentelemetry", "Fedora, RHEL, and derivatives"} {
		require.Contains(t, index, want)
	}
	debian := string(pages["debian/index.html"])
	require.Contains(t, debian, debianKey)
	require.Contains(t, debian, "This repository supports Debian 12 and newer, on")
	require.Contains(t, debian, "URIs: https://packages.example.org/debian/\n")
	require.NotContains(t, debian, ubuntuKey)
	require.NotContains(t, debian, "sudo dnf install")
	rpm := string(pages["rpm/index.html"])
	require.Contains(t, rpm, "sudo curl -fsSL -o /etc/yum.repos.d/opentelemetry.repo "+repoFile)
	require.Contains(t, rpm, "Python on EL 9")
	require.NotContains(t, rpm, "sudo apt install")

	for key, page := range pages {
		html := string(page)
		require.True(t, strings.HasPrefix(html, "<!DOCTYPE html>"), key)
		require.Contains(t, html, `<link rel="canonical" href="https://packages.example.org/`+strings.TrimSuffix(key, "index.html")+`">`, key)
		// The heredoc that adds the APT source must survive HTML escaping.
		if strings.Contains(html, "sources.list.d") {
			require.Contains(t, html, "&gt; /dev/null &lt;&lt;EOF\nTypes: deb\n", key)
		}
		// The pages are standalone: no stylesheets, scripts, fonts, or images from other hosts.
		for _, external := range []string{"<link rel=\"stylesheet\"", "src=\"http", "@import", "url(http"} {
			require.NotContains(t, html, external, key)
		}
	}
}

// TestSitePagesRejectInvalidInput checks the same base URL validation as the generated repo file.
func TestSitePagesRejectInvalidInput(t *testing.T) {
	for _, bad := range []string{"", "file:///tmp/mirror", "https://example.org?query=1"} {
		_, err := SitePages(bad, []string{"debian"})
		require.Error(t, err, bad)
	}
	_, err := SitePages("https://packages.example.org", nil)
	require.Error(t, err)
	_, err = SitePages("https://packages.example.org", []string{"../debian"})
	require.Error(t, err)
}

// TestSyncPublishesPagesWithoutRelease checks that pages are written after the repository metadata, replace an existing page only by ETag, and are written even when no repository changed.
func TestSyncPublishesPagesWithoutRelease(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	origin := serveFiles(t, repositoryFiles("debian", files))
	source := sourceForTest(t, origin.URL, origin.URL)
	keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(files["Release.key"]))
	require.NoError(t, err)
	source.fingerprint = hex.EncodeToString(keys[0].PrimaryKey.Fingerprint)
	store := storeForSnapshots(&Snapshot{Repository: "debian", Metadata: files})
	store.objects["index.html"] = Object{Data: []byte("<p>previous landing page</p>"), ETag: `"previous"`}
	options := SyncOptions{Repositories: []string{"debian"}, BaseURL: "https://packages.example.org", Snapshots: 2}

	options.DryRun = true
	result, err := Sync(t.Context(), source, store, options)
	require.NoError(t, err)
	require.Equal(t, 2, result.Pages)
	require.Empty(t, store.events, "dry runs perform no writes")

	options.DryRun = false
	result, err = Sync(t.Context(), source, store, options)
	require.NoError(t, err)
	require.Zero(t, result.Metadata)
	require.Equal(t, 2, result.Pages)
	require.Equal(t, []string{"put debian/index.html", "put index.html"}, store.events)
	require.Equal(t, PutOptions{IfAbsent: true, ContentType: "text/html; charset=utf-8", CacheControl: "public, max-age=3600"}, store.conditions["debian/index.html"])
	require.Equal(t, PutOptions{IfMatch: `"previous"`, ContentType: "text/html; charset=utf-8", CacheControl: "public, max-age=3600"}, store.conditions["index.html"])
	require.Contains(t, string(store.objects["index.html"].Data), "OpenTelemetry Linux packages")

	writes := len(store.events)
	result, err = Sync(t.Context(), source, store, options)
	require.NoError(t, err)
	require.Zero(t, result.Pages)
	require.Len(t, store.events, writes, "unchanged pages are not rewritten")
}

// TestSupportedReleasesJoinsWithOxfordComma checks the overview sentence for one, two, and three repositories.
func TestSupportedReleasesJoinsWithOxfordComma(t *testing.T) {
	page := func(names ...string) sitePage {
		var p sitePage
		for _, name := range names {
			p.Repos = append(p.Repos, newSiteRepository("https://packages.example.org", name))
		}
		return p
	}
	require.Equal(t, "Debian 12 and newer", page("debian").SupportedReleases())
	require.Equal(t, "Debian 12 and newer and Ubuntu 22.04 and newer", page("debian", "ubuntu").SupportedReleases())
	require.Equal(t, "Debian 12 and newer, Ubuntu 22.04 and newer, and fork", page("debian", "ubuntu", "fork").SupportedReleases())
}
