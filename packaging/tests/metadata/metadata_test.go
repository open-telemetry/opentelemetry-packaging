// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package metadata_test validates that built packages declare correct metadata
// (Provides, Depends, Suggests, Recommends) and contain the expected files.
// These tests run on the host against built .deb/.rpm artifacts — no containers
// or CLI tools (dpkg-deb, rpm) needed; packages are parsed natively in Go.
package metadata_test

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavaliergopher/cpio"
	"github.com/cavaliergopher/rpm"
	"github.com/klauspost/compress/zstd"
	"github.com/open-telemetry/opentelemetry-packaging/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"
	"pault.ag/go/debian/deb"
)

// --------------------------------------------------------------------------
// Helpers
// --------------------------------------------------------------------------

// packagesDir returns the directory the packages under test live in.
//
// PACKAGES_DIR names it: the debbuild or rpmbuild output of the OBS specs, as
// the integration-test-deb-rebuild and integration-test-obs-rpm-rebuild targets
// set it. There is no default, because no build writes packages anywhere else;
// unset, the tests skip, which bare `go test ./packaging/tests/...` relies on.
//
// A relative override resolves against the repository root, not the working
// directory: go test runs in the package directory, so filepath.Abs would look
// under packaging/tests/metadata/ and every assertion would silently skip.
func packagesDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("PACKAGES_DIR")
	if dir == "" {
		t.Skip("PACKAGES_DIR is not set; run make integration-test-deb-rebuild or make integration-test-obs-rpm-rebuild")
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(testutil.RepoRoot(t), dir)
}

// TestPackagesDir covers the override itself: every other test here skips when
// it finds no packages, so a broken override reads as a pass, not a failure.
func TestPackagesDir(t *testing.T) {
	root := testutil.RepoRoot(t)

	t.Run("resolves a relative override against the repository root", func(t *testing.T) {
		t.Setenv("PACKAGES_DIR", "build/rebuild")
		assert.Equal(t, filepath.Join(root, "build", "rebuild"), packagesDir(t),
			"go test runs in the package directory, so a relative override must not resolve against it")
	})

	t.Run("passes an absolute override through", func(t *testing.T) {
		abs := filepath.Join(t.TempDir(), "packages")
		t.Setenv("PACKAGES_DIR", abs)
		assert.Equal(t, abs, packagesDir(t))
	})
}

// findPackage finds a .deb or .rpm file matching the given name prefix in the
// package directory.
func findPackage(t *testing.T, namePrefix, ext string) string {
	t.Helper()
	pattern := filepath.Join(packagesDir(t), namePrefix+"*"+ext)
	matches, err := filepath.Glob(pattern)
	require.NoError(t, err)
	require.NotEmpty(t, matches, "no %s package found matching %s", ext, pattern)
	return matches[0]
}

// openDeb opens a .deb file and returns the parsed Deb struct.
func openDeb(t *testing.T, path string) *deb.Deb {
	t.Helper()
	d, closer, err := deb.LoadFile(path)
	require.NoError(t, err)
	t.Cleanup(func() { closer() })
	return d
}

// debProvides returns the Provides field from a .deb's control paragraph.
func debProvides(t *testing.T, d *deb.Deb) string {
	t.Helper()
	return d.Control.Paragraph.Values["Provides"]
}

// debDataFiles returns all file paths from the .deb data archive.
func debDataFiles(t *testing.T, path string) []string {
	t.Helper()
	d, closer, err := deb.LoadFile(path)
	require.NoError(t, err)
	defer closer()

	var paths []string
	for {
		hdr, err := d.Data.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		paths = append(paths, hdr.Name)
	}
	return paths
}

// debExtractFile extracts a single file from the .deb data archive and returns
// its contents.
func debExtractFile(t *testing.T, path, target string) string {
	t.Helper()
	d, closer, err := deb.LoadFile(path)
	require.NoError(t, err)
	defer closer()

	for {
		hdr, err := d.Data.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		// Normalize: strip leading "./" if present.
		name := strings.TrimPrefix(hdr.Name, ".")
		if name == target || strings.TrimPrefix(name, "/") == strings.TrimPrefix(target, "/") {
			data, err := io.ReadAll(d.Data)
			require.NoError(t, err)
			return string(data)
		}
	}
	t.Fatalf("file %s not found in %s", target, path)
	return ""
}

// pathsContain checks if any path in the list contains the given substring.
// assertPerInterpreterManifests checks that every bundled interpreter carries
// the dependency manifest sitecustomize.py reads to detect version conflicts.
//
// The manifest is per interpreter because the wheels are: the bundle ships one
// directory per supported CPython ABI tag, and sitecustomize.py reads the
// manifest from the one matching the running interpreter. A manifest at the
// bundle root would be read by nothing.
func assertPerInterpreterManifests(t *testing.T, paths []string) {
	t.Helper()

	const bundle = "/usr/lib/opentelemetry/python/glibc/"
	interpreters := map[string]bool{}
	for _, p := range paths {
		i := strings.Index(p, bundle)
		if i < 0 {
			continue
		}
		rest := strings.TrimPrefix(p[i:], bundle)
		tag, _, found := strings.Cut(rest, "/")
		if found && strings.HasPrefix(tag, "cp3") {
			interpreters[tag] = true
		}
	}
	require.NotEmpty(t, interpreters, "no bundled interpreter directory found under %s", bundle)

	for tag := range interpreters {
		assert.True(t, pathsContain(paths, bundle+tag+"/all-dependencies.txt"),
			"interpreter %s should carry the all-dependencies.txt conflict manifest", tag)
	}
}

func pathsContain(paths []string, substr string) bool {
	for _, p := range paths {
		if strings.Contains(p, substr) {
			return true
		}
	}
	return false
}

// findRpmByName finds an .rpm file whose package Name() matches exactly.
// This is needed for the metapackage ("opentelemetry") because filename-prefix
// matching cannot distinguish it from "opentelemetry-injector", etc.
func findRpmByName(t *testing.T, name string) string {
	t.Helper()
	dir := packagesDir(t)
	matches, err := filepath.Glob(filepath.Join(dir, "*.rpm"))
	require.NoError(t, err)
	for _, m := range matches {
		p, err := rpm.Open(m)
		if err != nil {
			continue
		}
		if p.Name() == name {
			return m
		}
	}
	t.Fatalf("no .rpm package with Name=%q found in %s", name, dir)
	return ""
}

// openRpm opens an .rpm file and returns the parsed Package.
func openRpm(t *testing.T, path string) *rpm.Package {
	t.Helper()
	p, err := rpm.Open(path)
	require.NoError(t, err)
	return p
}

// rpmDepsContain checks if a dependency slice contains the named package.
func rpmDepsContain(deps []rpm.Dependency, name string) bool {
	for _, d := range deps {
		if d.Name() == name {
			return true
		}
	}
	return false
}

// rpmFileNames returns all file paths from an RPM package.
func rpmFileNames(p *rpm.Package) []string {
	var names []string
	for _, f := range p.Files() {
		names = append(names, f.Name())
	}
	return names
}

// hasDebPackages returns true if .deb packages have been built.
func hasDebPackages(t *testing.T) bool {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(packagesDir(t), "*.deb"))
	return len(matches) > 0
}

// hasRpmPackages returns true if .rpm packages have been built.
func hasRpmPackages(t *testing.T) bool {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(packagesDir(t), "*.rpm"))
	return len(matches) > 0
}

func skipIfNoDebPackages(t *testing.T) {
	t.Helper()
	if !hasDebPackages(t) {
		t.Skipf("no .deb packages found in %s — run 'make integration-test-deb-rebuild', or point PACKAGES_DIR at a directory of .deb packages", packagesDir(t))
	}
}

func skipIfNoRpmPackages(t *testing.T) {
	t.Helper()
	if !hasRpmPackages(t) {
		t.Skipf("no .rpm packages found in %s — run 'make integration-test-obs-rpm-rebuild', or point PACKAGES_DIR at a directory of .rpm packages", packagesDir(t))
	}
}

// --------------------------------------------------------------------------
// DEB Package Metadata Tests
// --------------------------------------------------------------------------

func TestDebInjectorMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-injector_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-injector1",
		"injector should Provide opentelemetry-injector1")
	assert.NotContains(t, d.Control.Depends.String(), "sed",
		"injector should not depend on sed")
	assert.NotContains(t, d.Control.Depends.String(), "grep",
		"injector should not depend on grep")
}

func TestDebInjectorContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-injector_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/injector/libotelinject.so"),
		"should contain injector library")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/injector.conf"),
		"should contain injector config")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/default_env.conf"),
		"should contain default env config")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d"),
		"should contain conf.d directory")
	assert.True(t, pathsContain(paths, "/usr/share/man/"),
		"should contain man page")
}

func TestDebJavaMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-java-autoinstrumentation1",
		"Java package should Provide opentelemetry-java-autoinstrumentation1")
	assert.NotContains(t, d.Control.Depends.String(), "opentelemetry-injector",
		"Java package should not hard-depend on injector")
}

func TestDebJavaContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/java/opentelemetry-javaagent.jar"),
		"should contain Java agent JAR")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d/java.conf"),
		"should contain Java conf.d drop-in")
}

func TestDebNodejsMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-nodejs-autoinstrumentation1",
		"Node.js package should Provide opentelemetry-nodejs-autoinstrumentation1")
	assert.NotContains(t, d.Control.Depends.String(), "opentelemetry-injector",
		"Node.js package should not hard-depend on injector")
}

func TestDebNodejsContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "register.js"),
		"should contain Node.js register.js")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d/nodejs.conf"),
		"should contain Node.js conf.d drop-in")
}

func TestDebDotnetMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-dotnet-autoinstrumentation1",
		".NET package should Provide opentelemetry-dotnet-autoinstrumentation1")
	assert.NotContains(t, d.Control.Depends.String(), "opentelemetry-injector",
		".NET package should not hard-depend on injector")
}

func TestDebDotnetContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d/dotnet.conf"),
		"should contain .NET conf.d drop-in")
}

func TestDebPythonMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-python-autoinstrumentation1",
		"Python package should Provide opentelemetry-python-autoinstrumentation1")
	assert.NotContains(t, d.Control.Depends.String(), "opentelemetry-injector",
		"Python package should not hard-depend on injector")
}

func TestDebPythonContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/python/glibc/sitecustomize.py"),
		"should contain sitecustomize.py under the glibc/ prefix")
	assertPerInterpreterManifests(t, paths)
	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/python/otel-config-check"),
		"should contain the otel-config-check validator")
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d/python.conf"),
		"should contain Python conf.d drop-in")
}

func TestDebRubyMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, debProvides(t, d), "opentelemetry-ruby-autoinstrumentation1",
		"Ruby package should Provide opentelemetry-ruby-autoinstrumentation1")
	assert.NotContains(t, d.Control.Depends.String(), "opentelemetry-injector",
		"Ruby package should not hard-depend on injector")
}

func TestDebRubyContents(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation_", ".deb")
	paths := debDataFiles(t, pkg)

	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/ruby/glibc/opentelemetry-auto-instrumentation.rb"))
	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/ruby/glibc/gems/opentelemetry-auto-instrumentation-"))
	assert.True(t, pathsContain(paths, "/usr/lib/opentelemetry/ruby/glibc/gems/google-protobuf-"))
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/injector/conf.d/ruby.conf"))
	assert.True(t, pathsContain(paths, "/etc/opentelemetry/ruby/otel-config.yaml"))
	assert.True(t, pathsContain(paths, "/lib/opentelemetry/auto_instrumentation/version.rb"))
}

// Nothing a package ships may be writable by anyone but its owner.
//
// This is the assertion the debbuild path most needs, and the one its specs
// work hardest for. Package managers build under a umask the packager does not
// choose, 002 on the Open Build Service, and debbuild creates the package's
// directories and recompresses its man pages itself, under that umask. The
// specs override %__mkdir_p and %__gzip to force 022, which are macros
// internal to debbuild: an upstream release that renamed either would leave
// every assertion on the generated spec passing, and ship directories the
// group can write to. Only a built package shows it.
func TestDebPackagesAreNotGroupWritable(t *testing.T) {
	skipIfNoDebPackages(t)

	matches, err := filepath.Glob(filepath.Join(packagesDir(t), "*.deb"))
	require.NoError(t, err)
	require.NotEmpty(t, matches)

	for _, pkg := range matches {
		t.Run(filepath.Base(pkg), func(t *testing.T) {
			d, closer, err := deb.LoadFile(pkg)
			require.NoError(t, err)
			defer closer()

			entries := 0
			for {
				hdr, err := d.Data.Next()
				if err == io.EOF {
					break
				}
				require.NoError(t, err)
				entries++

				// Symlink modes are not meaningful: dpkg recreates them from
				// the target, and tar records them inconsistently.
				if hdr.Typeflag == tar.TypeSymlink {
					continue
				}
				// The archive root stands for "/", which dpkg owns and never
				// chmods from a package: installing one that carries "./" at
				// 0775 leaves "/" at 0755. debbuild creates the directory the
				// package is built from with Perl's mkdir, outside the mkdir
				// macro the specs override, so under the umask the Open Build
				// Service runs with it is group-writable and nothing in a spec
				// can reach it. It is the one entry here that is inert.
				if path.Clean(hdr.Name) == "." {
					continue
				}
				assert.Zero(t, hdr.FileInfo().Mode().Perm()&0o022,
					"%s is writable beyond its owner (mode %04o)", hdr.Name, hdr.FileInfo().Mode().Perm())
			}
			require.NotZero(t, entries, "package has no data entries")
		})
	}
}

// configDir is where the packages ship the files administrators edit.
const configDir = "/etc/opentelemetry/"

// assertEndsWithNewline fails unless a non-empty config file ends with "\n".
//
// The README has administrators append settings with `tee -a`. Without a final
// newline, the first appended line is glued onto the file's last line, which
// is a comment, and the setting is silently ignored (issue #204).
func assertEndsWithNewline(t *testing.T, name string, data []byte) {
	t.Helper()
	if len(data) == 0 {
		return
	}
	assert.True(t, data[len(data)-1] == '\n',
		"%s does not end with a newline, so a line appended to it joins its last line", name)
}

// Every config file must end with a newline, so appending to it starts a new
// line.
func TestDebConfigFilesEndWithNewline(t *testing.T) {
	skipIfNoDebPackages(t)

	matches, err := filepath.Glob(filepath.Join(packagesDir(t), "*.deb"))
	require.NoError(t, err)
	require.NotEmpty(t, matches)

	checked := 0
	for _, pkg := range matches {
		d, closer, err := deb.LoadFile(pkg)
		require.NoError(t, err)

		for {
			hdr, err := d.Data.Next()
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			name := "/" + strings.TrimPrefix(path.Clean(hdr.Name), "/")
			if hdr.Typeflag != tar.TypeReg || !strings.HasPrefix(name, configDir) {
				continue
			}
			data, err := io.ReadAll(d.Data)
			require.NoError(t, err)
			assertEndsWithNewline(t, filepath.Base(pkg)+":"+name, data)
			checked++
		}
		closer()
	}
	require.NotZero(t, checked, "no config files found under %s", configDir)
}

func TestDebMetapackageMetadata(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry_", ".deb")
	d := openDeb(t, pkg)
	depends := d.Control.Depends.String()

	assert.Contains(t, depends, "opentelemetry-injector1",
		"metapackage should depend on opentelemetry-injector1")

	// Language packages should be in Recommends, NOT in Depends.
	assert.NotContains(t, depends, "opentelemetry-java-autoinstrumentation1",
		"metapackage should not hard-depend on Java — should be in Recommends")
	assert.NotContains(t, depends, "opentelemetry-nodejs-autoinstrumentation1",
		"metapackage should not hard-depend on Node.js — should be in Recommends")
	assert.NotContains(t, depends, "opentelemetry-dotnet-autoinstrumentation1",
		"metapackage should not hard-depend on .NET — should be in Recommends")
	assert.NotContains(t, depends, "opentelemetry-python-autoinstrumentation1",
		"metapackage should not hard-depend on Python — should be in Recommends")
	assert.NotContains(t, depends, "opentelemetry-ruby-autoinstrumentation1",
		"metapackage should not hard-depend on Ruby — should be in Recommends")

	// Should NOT depend on concrete package names.
	assert.NotContains(t, depends, "opentelemetry-injector ",
		"metapackage should not depend on concrete injector package name")

	// Check it does not have any files beyond doc.
	paths := debDataFiles(t, pkg)
	for _, p := range paths {
		name := strings.TrimPrefix(p, ".")
		if name == "" || strings.Contains(name, "/usr/share/doc/") {
			continue
		}
		// Directories are fine.
		if strings.HasSuffix(name, "/") {
			continue
		}
		assert.Contains(t, name, "/usr/share/doc/",
			"metapackage should only contain doc files, found: %s", name)
	}
}

// --------------------------------------------------------------------------
// DEB Conf.d content validation
// --------------------------------------------------------------------------

func TestDebJavaConfDContent(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation_", ".deb")
	content := debExtractFile(t, pkg, "/etc/opentelemetry/injector/conf.d/java.conf")

	assert.Contains(t, content, "/usr/lib/opentelemetry/java/opentelemetry-javaagent.jar",
		"java.conf should reference the correct JAR path")
}

func TestDebNodejsConfDContent(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation_", ".deb")
	content := debExtractFile(t, pkg, "/etc/opentelemetry/injector/conf.d/nodejs.conf")

	assert.Contains(t, content, "register.js",
		"nodejs.conf should reference register.js")
}

func TestDebDotnetConfDContent(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation_", ".deb")
	content := debExtractFile(t, pkg, "/etc/opentelemetry/injector/conf.d/dotnet.conf")

	assert.Contains(t, content, "/usr/lib/opentelemetry/dotnet",
		"dotnet.conf should reference the correct path prefix")
}

func TestDebPythonConfDContent(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation_", ".deb")
	content := debExtractFile(t, pkg, "/etc/opentelemetry/injector/conf.d/python.conf")

	assert.Contains(t, content, "python_auto_instrumentation_agent_path_prefix=/usr/lib/opentelemetry/python",
		"python.conf should register the agent path prefix")
}

// --------------------------------------------------------------------------
// DEB Suggests validation
// --------------------------------------------------------------------------

func TestDebJavaSuggestsInjector(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, d.Control.Suggests.String(), "opentelemetry-injector1",
		"Java package should Suggest opentelemetry-injector1")
}

func TestDebNodejsSuggestsInjector(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, d.Control.Suggests.String(), "opentelemetry-injector1",
		"Node.js package should Suggest opentelemetry-injector1")
}

func TestDebDotnetSuggestsInjector(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, d.Control.Suggests.String(), "opentelemetry-injector1",
		".NET package should Suggest opentelemetry-injector1")
}

func TestDebPythonSuggestsInjector(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, d.Control.Suggests.String(), "opentelemetry-injector1",
		"Python package should Suggest opentelemetry-injector1")
}

func TestDebRubySuggestsInjector(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation_", ".deb")
	d := openDeb(t, pkg)

	assert.Contains(t, d.Control.Suggests.String(), "opentelemetry-injector1",
		"Ruby package should Suggest opentelemetry-injector1")
}

// --------------------------------------------------------------------------
// DEB Recommends validation
// --------------------------------------------------------------------------

func TestDebMetapackageRecommendsLanguagePackages(t *testing.T) {
	skipIfNoDebPackages(t)

	pkg := findPackage(t, "opentelemetry_", ".deb")
	d := openDeb(t, pkg)
	recommends := d.Control.Recommends.String()

	assert.Contains(t, recommends, "opentelemetry-java-autoinstrumentation1",
		"metapackage should Recommend opentelemetry-java-autoinstrumentation1")
	assert.Contains(t, recommends, "opentelemetry-nodejs-autoinstrumentation1",
		"metapackage should Recommend opentelemetry-nodejs-autoinstrumentation1")
	assert.Contains(t, recommends, "opentelemetry-dotnet-autoinstrumentation1",
		"metapackage should Recommend opentelemetry-dotnet-autoinstrumentation1")
	assert.Contains(t, recommends, "opentelemetry-python-autoinstrumentation1",
		"metapackage should Recommend opentelemetry-python-autoinstrumentation1")
	assert.Contains(t, recommends, "opentelemetry-ruby-autoinstrumentation1",
		"metapackage should Recommend opentelemetry-ruby-autoinstrumentation1")
}

// --------------------------------------------------------------------------
// RPM Package Metadata Tests
// --------------------------------------------------------------------------

func TestRpmInjectorMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-injector-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-injector1"),
		"injector should Provide opentelemetry-injector1")

	for _, dep := range p.Requires() {
		assert.NotEqual(t, "sed", dep.Name(), "injector should not require sed")
		assert.NotEqual(t, "grep", dep.Name(), "injector should not require grep")
	}
}

func TestRpmInjectorContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-injector-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/injector/libotelinject.so"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/injector.conf"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/default_env.conf"))
}

func TestRpmJavaMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-java-autoinstrumentation1"),
		"Java RPM should Provide opentelemetry-java-autoinstrumentation1")

	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-injector"),
		"Java RPM should not hard-require injector")
}

func TestRpmJavaContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/java/opentelemetry-javaagent.jar"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/conf.d/java.conf"))
}

func TestRpmNodejsMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-nodejs-autoinstrumentation1"),
		"Node.js RPM should Provide opentelemetry-nodejs-autoinstrumentation1")

	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-injector"),
		"Node.js RPM should not hard-require injector")
}

func TestRpmNodejsContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "register.js"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/conf.d/nodejs.conf"))
}

func TestRpmDotnetMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-dotnet-autoinstrumentation1"),
		".NET RPM should Provide opentelemetry-dotnet-autoinstrumentation1")

	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-injector"),
		".NET RPM should not hard-require injector")
}

func TestRpmDotnetContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/conf.d/dotnet.conf"))
}

func TestRpmPythonMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-python-autoinstrumentation1"),
		"Python RPM should Provide opentelemetry-python-autoinstrumentation1")

	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-injector"),
		"Python RPM should not hard-require injector")
}

func TestRpmPythonContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/python/glibc/sitecustomize.py"))
	assertPerInterpreterManifests(t, names)
	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/python/otel-config-check"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/conf.d/python.conf"))
}

func TestRpmRubyMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Provides(), "opentelemetry-ruby-autoinstrumentation1"))
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-injector"))
}

func TestRpmRubyContents(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)
	names := rpmFileNames(p)

	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/ruby/glibc/opentelemetry-auto-instrumentation.rb"))
	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/ruby/glibc/gems/opentelemetry-auto-instrumentation-"))
	assert.True(t, pathsContain(names, "/usr/lib/opentelemetry/ruby/glibc/gems/google-protobuf-"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/injector/conf.d/ruby.conf"))
	assert.True(t, pathsContain(names, "/etc/opentelemetry/ruby/otel-config.yaml"))
	assert.True(t, pathsContain(names, "/lib/opentelemetry/auto_instrumentation/version.rb"))
}

func TestRpmMetapackageMetadata(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findRpmByName(t, "opentelemetry")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Requires(), "opentelemetry-injector1"),
		"metapackage should Require opentelemetry-injector1")

	// Language packages should be in Recommends, NOT in Requires.
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-java-autoinstrumentation1"),
		"metapackage should not hard-require Java — should be in Recommends")
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-nodejs-autoinstrumentation1"),
		"metapackage should not hard-require Node.js — should be in Recommends")
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-dotnet-autoinstrumentation1"),
		"metapackage should not hard-require .NET — should be in Recommends")
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-python-autoinstrumentation1"),
		"metapackage should not hard-require Python — should be in Recommends")
	assert.False(t, rpmDepsContain(p.Requires(), "opentelemetry-ruby-autoinstrumentation1"),
		"metapackage should not hard-require Ruby — should be in Recommends")
}

// --------------------------------------------------------------------------
// RPM Suggests validation
// --------------------------------------------------------------------------

func TestRpmJavaSuggestsInjector(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-java-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Suggests(), "opentelemetry-injector1"),
		"Java RPM should Suggest opentelemetry-injector1")
}

func TestRpmNodejsSuggestsInjector(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-nodejs-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Suggests(), "opentelemetry-injector1"),
		"Node.js RPM should Suggest opentelemetry-injector1")
}

func TestRpmDotnetSuggestsInjector(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-dotnet-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Suggests(), "opentelemetry-injector1"),
		".NET RPM should Suggest opentelemetry-injector1")
}

func TestRpmPythonSuggestsInjector(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-python-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Suggests(), "opentelemetry-injector1"),
		"Python RPM should Suggest opentelemetry-injector1")
}

func TestRpmRubySuggestsInjector(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findPackage(t, "opentelemetry-ruby-autoinstrumentation-", ".rpm")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Suggests(), "opentelemetry-injector1"),
		"Ruby RPM should Suggest opentelemetry-injector1")
}

// --------------------------------------------------------------------------
// RPM Recommends validation
// --------------------------------------------------------------------------

func TestRpmMetapackageRecommendsLanguagePackages(t *testing.T) {
	skipIfNoRpmPackages(t)

	pkg := findRpmByName(t, "opentelemetry")
	p := openRpm(t, pkg)

	assert.True(t, rpmDepsContain(p.Recommends(), "opentelemetry-java-autoinstrumentation1"))
	assert.True(t, rpmDepsContain(p.Recommends(), "opentelemetry-nodejs-autoinstrumentation1"))
	assert.True(t, rpmDepsContain(p.Recommends(), "opentelemetry-dotnet-autoinstrumentation1"))
	assert.True(t, rpmDepsContain(p.Recommends(), "opentelemetry-python-autoinstrumentation1"))
	assert.True(t, rpmDepsContain(p.Recommends(), "opentelemetry-ruby-autoinstrumentation1"))
}

// rpmPayloadReader opens the decompressed cpio payload of an RPM. rpmbuild
// writes xz or zstd depending on the distribution, and gzip where a build
// configures it.
func rpmPayloadReader(t *testing.T, path string) *cpio.Reader {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })

	p, err := rpm.Read(f)
	require.NoError(t, err)
	require.Equal(t, "cpio", p.PayloadFormat())

	var r io.Reader
	switch c := p.PayloadCompression(); c {
	case "gzip":
		gz, err := gzip.NewReader(f)
		require.NoError(t, err)
		r = gz
	case "xz":
		r, err = xz.NewReader(f)
		require.NoError(t, err)
	case "zstd":
		zr, err := zstd.NewReader(f)
		require.NoError(t, err)
		t.Cleanup(zr.Close)
		r = zr
	default:
		t.Fatalf("%s: unsupported payload compression %q", path, c)
	}
	return cpio.NewReader(r)
}

// Every config file must end with a newline, so appending to it starts a new
// line.
func TestRpmConfigFilesEndWithNewline(t *testing.T) {
	skipIfNoRpmPackages(t)

	matches, err := filepath.Glob(filepath.Join(packagesDir(t), "*.rpm"))
	require.NoError(t, err)
	require.NotEmpty(t, matches)

	checked := 0
	for _, pkg := range matches {
		r := rpmPayloadReader(t, pkg)
		for {
			hdr, err := r.Next()
			if err == io.EOF {
				break
			}
			require.NoError(t, err)
			name := "/" + strings.TrimPrefix(path.Clean(hdr.Name), "/")
			if !hdr.Mode.IsRegular() || !strings.HasPrefix(name, configDir) {
				continue
			}
			data, err := io.ReadAll(r)
			require.NoError(t, err)
			assertEndsWithNewline(t, filepath.Base(pkg)+":"+name, data)
			checked++
		}
	}
	require.NotZero(t, checked, "no config files found under %s", configDir)
}

// --------------------------------------------------------------------------
// Host tool detection — print a helpful message if tools are missing
// --------------------------------------------------------------------------

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
