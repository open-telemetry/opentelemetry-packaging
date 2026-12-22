// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"slices"
	"strings"
)

// The landing pages are the only bucket objects that OBS does not publish
// besides the generated RPM repo file. People who open the mirror in a
// browser, for example from a blog post, land on installation instructions
// rather than on an error page.
//
//go:embed site/*.tmpl
var siteFiles embed.FS

var siteLayout = template.Must(template.ParseFS(siteFiles, "site/layout.html.tmpl", "site/logo.svg.tmpl", "site/partials.html.tmpl"))

const (
	siteIndex       = "index.html"
	siteContentType = "text/html; charset=utf-8"
	// siteCacheControl lets browsers and CDN caches keep a page for an hour.
	// Unlike repository metadata, pages have no consistency requirement with
	// other objects, so a stale page is merely out of date.
	siteCacheControl = "public, max-age=3600"
)

// siteLanguage is one language auto-instrumentation package.
type siteLanguage struct {
	Name    string
	Package string
}

var siteLanguages = []siteLanguage{
	{Name: "Java", Package: "opentelemetry-java-autoinstrumentation"},
	{Name: "Node.js", Package: "opentelemetry-nodejs-autoinstrumentation"},
	{Name: ".NET", Package: "opentelemetry-dotnet-autoinstrumentation"},
	{Name: "Python", Package: "opentelemetry-python-autoinstrumentation"},
	{Name: "Ruby", Package: "opentelemetry-ruby-autoinstrumentation"},
}

// siteRepository describes one mirrored repository on the landing pages.
type siteRepository struct {
	Name      string // Bucket prefix, such as "debian".
	Title     string // Distribution name shown to readers.
	Kind      string // "apt" or "rpm".
	Format    string // "APT" or "RPM".
	Manager   string // Command that installs packages.
	KeyPath   string // Signing key, relative to URL.
	Releases  string // Supported releases, such as "Debian 12 and newer".
	URL       string // Public repository URL, without a trailing slash.
	Languages []siteLanguage
}

// siteRepositories holds the descriptions of the upstream repositories.
// Repositories with other names, such as a fork's, get generic descriptions.
var siteRepositories = map[string]siteRepository{
	"debian": {Title: "Debian", Releases: "Debian 12 and newer"},
	"ubuntu": {Title: "Ubuntu", Releases: "Ubuntu 22.04 and newer"},
	"rpm":    {Title: "Fedora, RHEL, and derivatives", Releases: "Fedora and RHEL-compatible distributions (EL 9 and newer)"},
}

func newSiteRepository(baseURL, name string) siteRepository {
	repo := siteRepositories[name]
	repo.Name = name
	if repo.Title == "" {
		repo.Title = name
	}
	if repo.Releases == "" {
		repo.Releases = repo.Title
	}
	repo.Kind, repo.Format, repo.Manager, repo.KeyPath = "apt", "APT", "apt", "Release.key"
	if name == "rpm" {
		repo.Kind, repo.Format, repo.Manager, repo.KeyPath = "rpm", "RPM", "dnf", "repodata/repomd.xml.key"
	}
	repo.URL = baseURL + "/" + name
	repo.Languages = siteLanguages
	return repo
}

// sitePage is the data that renders one landing page. Repo is nil on the
// overview page at the root of the mirror.
type sitePage struct {
	BaseURL   string
	Path      string // Directory the page is served from, such as "debian/".
	Repo      *siteRepository
	Repos     []siteRepository
	Languages []siteLanguage
}

// SupportedReleases lists the releases of every repository, so the overview
// page cannot drift from the repository pages: "A", "A and B", or
// "A, B, and C".
func (p sitePage) SupportedReleases() string {
	releases := make([]string, len(p.Repos))
	for i, repo := range p.Repos {
		releases[i] = repo.Releases
	}
	switch len(releases) {
	case 0:
		return ""
	case 1:
		return releases[0]
	case 2:
		return releases[0] + " and " + releases[1]
	}
	return strings.Join(releases[:len(releases)-1], ", ") + ", and " + releases[len(releases)-1]
}

// SitePages renders the landing pages: index.html at the root of the mirror
// with the instructions for every repository, and index.html at the root of
// each repository with the instructions for that one. Keys are bucket keys.
func SitePages(baseURL string, repositories []string) (map[string][]byte, error) {
	if _, err := parseHTTPURL(baseURL); err != nil {
		return nil, fmt.Errorf("mirror base URL: %w", err)
	}
	if len(repositories) == 0 {
		return nil, errors.New("at least one repository is required")
	}
	baseURL = strings.TrimRight(baseURL, "/")
	repos := make([]siteRepository, 0, len(repositories))
	for _, name := range repositories {
		if err := validRepository(name); err != nil {
			return nil, err
		}
		repos = append(repos, newSiteRepository(baseURL, name))
	}
	pages := map[string][]byte{}
	page := sitePage{BaseURL: baseURL, Repos: repos, Languages: siteLanguages}
	var err error
	if pages[siteIndex], err = renderSitePage("index.html.tmpl", page); err != nil {
		return nil, err
	}
	for i := range repos {
		page.Path, page.Repo = repos[i].Name+"/", &repos[i]
		if pages[page.Path+siteIndex], err = renderSitePage("repository.html.tmpl", page); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

func renderSitePage(name string, page sitePage) ([]byte, error) {
	tmpl, err := siteLayout.Clone()
	if err != nil {
		return nil, err
	}
	if tmpl, err = tmpl.ParseFS(siteFiles, "site/"+name); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout", page); err != nil {
		return nil, fmt.Errorf("rendering %s: %w", name, err)
	}
	return buf.Bytes(), nil
}

// siteUpdate is a landing page whose bucket object is missing or differs.
type siteUpdate struct {
	Key     string
	Data    []byte
	Current *Object
}

// planSite compares the rendered pages with the bucket, reading only the
// page objects, and returns the pages to write in key order.
func planSite(ctx context.Context, bucket ObjectReader, pages map[string][]byte) ([]siteUpdate, error) {
	var updates []siteUpdate
	for _, key := range slices.Sorted(maps.Keys(pages)) {
		object, err := bucket.Get(ctx, key)
		switch {
		case errors.Is(err, ErrObjectNotFound):
			updates = append(updates, siteUpdate{Key: key, Data: pages[key]})
		case err != nil:
			return nil, err
		case object.ETag == "":
			return nil, fmt.Errorf("page %s has no ETag", key)
		case !bytes.Equal(object.Data, pages[key]):
			updates = append(updates, siteUpdate{Key: key, Data: pages[key], Current: &object})
		}
	}
	return updates, nil
}

// publishSite writes the pages after the repositories, so a page never
// describes a repository before its metadata is in the bucket.
func publishSite(ctx context.Context, store Store, updates []siteUpdate, logf func(string, ...any)) error {
	for _, update := range updates {
		options := PutOptions{IfAbsent: true, ContentType: siteContentType, CacheControl: siteCacheControl}
		if update.Current != nil {
			options.IfAbsent, options.IfMatch = false, update.Current.ETag
		}
		if err := putMetadata(ctx, store, update.Key, update.Data, options); err != nil {
			return fmt.Errorf("publishing page %s (rerun after a conflict): %w", update.Key, err)
		}
		if logf != nil {
			logf("page published: %s", update.Key)
		}
	}
	return nil
}
