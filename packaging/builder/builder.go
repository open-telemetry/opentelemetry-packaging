// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package builder describes the OpenTelemetry DEB and RPM packages and
// prepares what builds them.
//
// Each component (injector, java, nodejs, dotnet, python, meta) is described as
// a Component that carries the package metadata declaratively and knows how to
// stage its payload, as Contents (see package payload). WriteOBSSources stages the
// payload into the source archive and spec the Open Build Service builds with
// rpmbuild and debbuild (see obssources.go, obsspec.go, and stage.go). Build
// writes the same component as a package file with nfpm.
package builder

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/goreleaser/nfpm/v2"
	"github.com/goreleaser/nfpm/v2/files"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/payload"

	// Register packagers via init().
	_ "github.com/goreleaser/nfpm/v2/deb"
	_ "github.com/goreleaser/nfpm/v2/rpm"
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
	// Empty leaves nfpm's defaults in place: no DEB revision, RPM Release 1.
	Release      string
	Arch         string // Target architecture: amd64 or arm64
	PackagingDir string // Absolute path to the packaging/ directory
	OutputDir    string // Absolute path to the output directory
	// ConfigCheckBinary is the path to a prebuilt otel-config-check binary
	// for the target architecture, shipped inside the Python package. The
	// builder only assembles packages; the binary is cross-compiled upfront
	// (see the otel-config-check Makefile target).
	ConfigCheckBinary string

	// Vendor, Maintainer, License, Homepage and Section set the package
	// identity fields. Each falls back to the OpenTelemetry default when
	// empty, so a vendor building its own components (see the vendor package
	// recipe in docs/design/packages-meta-architecture.md) can brand them
	// without reimplementing the packaging rules.
	Vendor     string
	Maintainer string
	License    string
	Homepage   string
	// Section is the DEB archive section. It has no RPM counterpart, so it
	// reaches the DEB packagers only: nfpm's Section field, and the Group tag
	// debbuild writes out as Section.
	Section string

	// NoticeFile is the NOTICE shipped in the documentation directory of the
	// components that bundle third-party code. Empty resolves to the NOTICE
	// next to PackagingDir, which is this repository's layout.
	NoticeFile string
}

// Package identity, with the repository's own values as the defaults.
func (c Config) vendor() string     { return orDefault(c.Vendor, pkgVendor) }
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
	// RPMRecommends, when set, replaces Recommends in RPM packages, which
	// accept rich dependencies such as "(a if b)" that DEB packages do not.
	RPMRecommends []string
	Suggests      []string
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
	// RPMPostInstall and RPMPostTrans name lifecycle scripts that only RPM
	// packages run. A component sets PostInstall or RPMPostInstall, not both.
	RPMPostInstall string
	RPMPostTrans   string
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

// Arch returns the package architecture for the given format.
func (c Component) Arch(cfg Config, format string) string {
	if !c.Noarch {
		return cfg.Arch
	}
	if format == "rpm" {
		return "noarch"
	}
	return "all"
}

// formatDescription returns what the format's description field holds.
//
// The two formats divide summary from prose differently. RPM has a Summary tag
// of its own, so its %description is the prose alone. DEB has one field whose
// first line is the summary, so nfpm takes both joined, and writes the blank
// line between them as the " ." continuation the control format wants.
func (c Component) formatDescription(format string) string {
	if c.LongDescription == "" {
		return c.Description
	}
	if format == "rpm" {
		return c.LongDescription
	}
	return c.Description + "\n\n" + c.LongDescription
}

// Info stages the component's payload and returns a complete nfpm.Info for it.
// The returned cleanup function must be called once packaging completes.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func (c Component) Info(cfg Config, format string) (*nfpm.Info, func(), error) {
	contents, cleanup, err := c.ContentsFunc(cfg)
	if err != nil {
		return nil, cleanup, err
	}
	// The OBS sources are staged with payload.Expand, which takes every Source
	// literally. Running it here too makes a payload nfpm would accept but the
	// OBS staging would not, such as a glob or a directory as a file source,
	// fail on both paths alike.
	if _, err := payload.Expand(contents); err != nil {
		return nil, cleanup, fmt.Errorf("expanding contents for %s: %w", c.Name, err)
	}

	recommends := c.Relations.Recommends
	if format == "rpm" && c.Relations.RPMRecommends != nil {
		recommends = c.Relations.RPMRecommends
	}

	info := &nfpm.Info{
		Name:        c.PackageName,
		Version:     cfg.Version,
		Release:     cfg.Release,
		Arch:        c.Arch(cfg, format),
		Platform:    "linux",
		Section:     cfg.section(),
		Description: c.formatDescription(format),
		Vendor:      cfg.vendor(),
		Maintainer:  cfg.maintainer(),
		License:     cfg.license(),
		Homepage:    cfg.homepage(),
		// Sources are paths, never patterns, as payload.Expand reads them.
		DisableGlobbing: true,
		Overridables: nfpm.Overridables{
			Contents:   nfpmContents(contents),
			Provides:   c.Relations.Provides,
			Depends:    c.Relations.Depends,
			Recommends: recommends,
			Suggests:   c.Relations.Suggests,
			Conflicts:  c.Relations.Conflicts,
			Replaces:   c.Relations.Replaces,
			RPM: nfpm.RPM{
				Summary: c.Description,
			},
		},
	}

	scriptsDir := filepath.Join(cfg.PackagingDir, "common", "scripts")
	if c.PostInstall != "" {
		info.Overridables.Scripts.PostInstall = filepath.Join(scriptsDir, c.PostInstall)
	}
	if c.PreRemove != "" {
		info.Overridables.Scripts.PreRemove = filepath.Join(scriptsDir, c.PreRemove)
	}
	if format == "rpm" && c.RPMPostInstall != "" {
		info.Overridables.Scripts.PostInstall = filepath.Join(scriptsDir, c.RPMPostInstall)
	}
	if format == "rpm" && c.RPMPostTrans != "" {
		info.Overridables.RPM.Scripts.PostTrans = filepath.Join(scriptsDir, c.RPMPostTrans)
	}

	return info, cleanup, nil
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
	Meta,
}

// Build creates a single package file and returns its path.
//
// It writes nothing to stdout: progress reporting is the caller's business, and
// the returned path is what a caller needs to report or to hand to a signing or
// publishing step.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func Build(cfg Config, format string, comp Component) (string, error) {
	info, cleanup, err := comp.Info(cfg, format)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return "", fmt.Errorf("building info for %s: %w", comp.Name, err)
	}

	packager, err := nfpm.Get(format)
	if err != nil {
		return "", fmt.Errorf("getting %s packager: %w", format, err)
	}

	outPath := filepath.Join(cfg.OutputDir, packager.ConventionalFileName(info))

	f, err := os.Create(outPath)
	if err != nil {
		return "", fmt.Errorf("creating %s: %w", outPath, err)
	}

	if err := packager.Package(info, f); err != nil {
		f.Close()
		os.Remove(outPath)
		return "", fmt.Errorf("packaging %s: %w", comp.Name, err)
	}

	if err := f.Close(); err != nil {
		os.Remove(outPath)
		return "", fmt.Errorf("closing %s: %w", outPath, err)
	}

	return outPath, nil
}

// Common package metadata.
const (
	pkgVendor     = "OpenTelemetry"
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

// nfpmContents translates a payload into the entries nfpm packages, the same
// ones the helpers built when they returned nfpm types.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func nfpmContents(contents Contents) files.Contents {
	out := make(files.Contents, 0, len(contents))
	for _, c := range contents {
		fc := &files.Content{Source: c.Source, Destination: c.Destination}
		switch c.Type {
		case payload.TypeConfig:
			fc.Type = files.TypeConfigNoReplace
		case payload.TypeDir:
			fc.Type = files.TypeDir
		case payload.TypeTree:
			fc.Type = files.TypeTree
		case payload.TypeSymlink:
			fc.Type = files.TypeSymlink
		}
		if c.Type != payload.TypeTree {
			fc.FileInfo = &files.ContentFileInfo{Mode: c.Mode}
		}
		out = append(out, fc)
	}
	return out
}
