// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package builder describes the OpenTelemetry DEB and RPM packages and
// prepares what builds them.
//
// Each component (injector, java, nodejs, dotnet, python, ruby, meta) is described as
// a Component that carries the package metadata declaratively and knows how to
// stage its payload, as Contents (see package payload). WriteOBSSources stages the
// payload into the source archive and spec the Open Build Service builds with
// rpmbuild and debbuild (see obssources.go, obsspec.go, and stage.go). Those
// specs are the only way the packages are built, on OBS and locally alike.
package builder

import (
	"os"
	"path/filepath"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/payload"
)

// Config holds build-wide settings.
type Config struct {
	Version string // Package version (without leading "v")
	// Release is the packaging revision: what distinguishes two packages built
	// from the same upstream Version. It becomes the DEB version's "-N"
	// revision and the RPM Release field, which is where each format expects
	// it. Writing a revision into Version instead puts an illegal hyphen in the
	// RPM Version field, and makes the rpmbuild path sort it as a pre-release —
	// below the unrevised version rather than above it.
	//
	// Empty means 1.
	Release      string
	Arch         string // Target architecture: amd64 or arm64
	PackagingDir string // Absolute path to the packaging/ directory
	// ConfigCheckBinary is the path to a prebuilt otel-config-check binary
	// for the target architecture, shipped inside the Python package. The
	// builder only assembles packages; the binary is cross-compiled upfront
	// (see the otel-config-check Makefile target).
	ConfigCheckBinary string

	// Maintainer, License, Homepage and Section set the package identity
	// fields. Each falls back to the OpenTelemetry default when empty, so a
	// vendor building its own components (see the vendor package recipe in
	// docs/design/packages-meta-architecture.md) can brand them without
	// reimplementing the packaging rules. There is no Vendor field: the spec
	// writes no Vendor tag, so that it does not override the one OBS stamps on
	// every RPM it builds. RPMs built with plain rpmbuild, as the local and CI
	// builds are, have no Vendor at all; a vendor that wants one sets it in
	// the project configuration of the build service it uses.
	Maintainer string
	License    string
	Homepage   string
	// Section is the DEB archive section. It has no RPM counterpart, so it
	// reaches the DEB package only, through the Group tag debbuild writes out
	// as Section.
	Section string

	// NoticeFile is the NOTICE shipped in the documentation directory of the
	// components that bundle third-party code. Empty resolves to the NOTICE
	// next to PackagingDir, which is this repository's layout.
	NoticeFile string
}

// Package identity, with the repository's own values as the defaults.
func (c Config) maintainer() string { return orDefault(c.Maintainer, pkgMaintainer) }
func (c Config) license() string    { return orDefault(c.License, pkgLicense) }
func (c Config) homepage() string   { return orDefault(c.Homepage, pkgHomepage) }
func (c Config) section() string    { return orDefault(c.Section, pkgSection) }

// noticeFile resolves the NOTICE path, defaulting to the file next to
// PackagingDir.
func (c Config) noticeFile() string {
	if c.NoticeFile != "" {
		return c.NoticeFile
	}
	return filepath.Join(filepath.Dir(c.PackagingDir), "NOTICE")
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// Relations declares a package's relationships to other packages.
// The values use the interface-versioned virtual names described in
// docs/design/packages-meta-architecture.md.
type Relations struct {
	Provides   []string
	Depends    []string
	Recommends []string
	Suggests   []string
	// Conflicts and Replaces let a package displace another one. A vendor
	// replacement declares the virtual name in Provides and the concrete
	// upstream name in both of these, which is what makes the package manager
	// swap the two in a single transaction.
	//
	// Replaces maps to DEB Replaces and RPM Obsoletes. The RPM side has a
	// visible consequence: with both repositories enabled, installing the
	// obsoleted name redirects to the replacement unless the client passes
	// --setopt=obsoletes=0.
	Conflicts []string
	Replaces  []string
}

// Component describes a single package to build.
type Component struct {
	// Name is the short component name used on the command line and as the
	// base name of the generated %files fragment.
	Name string
	// PackageName is the name of the produced package.
	PackageName string
	// Description is the one-line summary: the first line of the DEB
	// Description field, and the RPM Summary tag.
	Description string
	// LongDescription is the prose below the summary: the DEB extended
	// description, and the RPM %description. It must not repeat the summary,
	// which lintian reports as description-synopsis-is-duplicated. Empty
	// leaves the package with the summary alone.
	LongDescription string
	// Noarch marks a package whose payload is architecture independent. It
	// selects the "all" DEB architecture and the "noarch" RPM one.
	Noarch    bool
	Relations Relations
	// PostInstall and PreRemove name the lifecycle scripts in
	// packaging/common/scripts, empty when the component has none.
	PostInstall string
	PreRemove   string
	// ContentsFunc stages the component's payload and returns its contents. It
	// also returns a cleanup function that removes any staging directories,
	// which must be called once packaging completes.
	ContentsFunc ContentsFunc
}

// ContentsFunc stages a component's payload. It returns the staged contents
// and a cleanup function that removes any staging directories, which the
// caller must invoke once packaging completes. Naming the type lets code
// outside this package declare and compose payload builders.
type ContentsFunc func(cfg Config) (contents Contents, cleanup func(), err error)

// description returns what the spec's description section holds: the prose
// below the summary, or the summary itself when a component has no prose.
// debbuild has a Summary tag of its own, as rpm does, so neither format
// repeats the summary in its extended description.
func (c Component) description() string {
	if c.LongDescription == "" {
		return c.Description
	}
	return c.LongDescription
}

// ComponentByName returns the Component with the given name.
func ComponentByName(name string) (Component, bool) {
	for _, c := range AllComponents {
		if c.Name == name {
			return c, true
		}
	}
	return Component{}, false
}

// AllComponents lists every buildable component in dependency order.
var AllComponents = []Component{
	Injector,
	Java,
	Nodejs,
	Dotnet,
	Python,
	Ruby,
	Meta,
}

// Common package metadata.
const (
	pkgMaintainer = "The OpenTelemetry Authors"
	pkgLicense    = "Apache-2.0"
	pkgHomepage   = "https://github.com/open-telemetry/opentelemetry-packaging"
	// pkgSection is the DEB archive section, one of the values Debian Policy
	// 2.4 defines. These packages are host-installed monitoring agents, which
	// is what collectd and its kind are filed under. RPM has no equivalent:
	// the Group tag it corresponds to was deprecated and carries no meaning.
	pkgSection = "utils"
)

// Contents and Content are the payload a ContentsFunc returns, described in
// package payload. The aliases and the helpers below let code outside this
// repository write a ContentsFunc against this package alone.
type (
	Contents = payload.Contents
	Content  = payload.Content
)

// ConfigFile creates a Content entry for a configuration file.
func ConfigFile(src, dst string) *Content { return payload.ConfigFile(src, dst) }

// RegularFile creates a Content entry for a regular file.
func RegularFile(src, dst string, mode os.FileMode) *Content {
	return payload.RegularFile(src, dst, mode)
}

// Directory creates a Content entry for an empty directory.
func Directory(dst string) *Content { return payload.Directory(dst) }

// Tree creates a Content entry that includes an entire directory tree.
func Tree(src, dst string) *Content { return payload.Tree(src, dst) }

// The unexported aliases keep the in-repo components reading as before.
var (
	configFile  = ConfigFile
	regularFile = RegularFile
	directory   = Directory
	tree        = Tree
)
