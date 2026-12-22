// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixtureComponent is a minimal component standing in for a vendor package. It
// stages one file from a temporary directory, so it needs no PackagingDir.
func fixtureComponent(t *testing.T, rel Relations) Component {
	t.Helper()
	return Component{
		Name:        "fixture",
		PackageName: "fixture-autoinstrumentation",
		Description: "Fixture package",
		Noarch:      true,
		Relations:   rel,
		ContentsFunc: func(Config) (Contents, func(), error) {
			dir := t.TempDir()
			payload := filepath.Join(dir, "payload")
			if err := os.WriteFile(payload, []byte("payload\n"), 0o644); err != nil {
				return nil, nil, err
			}
			return Contents{
				RegularFile(payload, "/usr/lib/opentelemetry/fixture/payload", 0o644),
			}, func() {}, nil
		},
	}
}

// fixtureSpec renders the spec of the fixture component under cfg.
func fixtureSpec(t *testing.T, cfg Config, rel Relations) string {
	t.Helper()
	if cfg.PackagingDir == "" {
		cfg.PackagingDir = testConfig(t, cfg.Version).PackagingDir
	}
	var b strings.Builder
	require.NoError(t, WriteOBSSpec(cfg, fixtureComponent(t, rel), &b))
	return b.String()
}

// TestIdentityDefaults pins the promise that an empty Config keeps the
// repository's own package identity, so adding the override fields changes
// nothing for existing callers.
func TestIdentityDefaults(t *testing.T) {
	cfg := Config{Version: "1.2.3", Arch: "amd64"}

	assert.Equal(t, pkgMaintainer, cfg.maintainer())
	assert.Equal(t, pkgLicense, cfg.license())
	assert.Equal(t, pkgHomepage, cfg.homepage())
	assert.Equal(t, pkgSection, cfg.section())

	spec := fixtureSpec(t, cfg, Relations{})
	assert.Contains(t, spec, "Packager:       The OpenTelemetry Authors\n")
	assert.Contains(t, spec, "License:        Apache-2.0\n")
	assert.Contains(t, spec, "URL:            "+pkgHomepage+"\n")
	// Without a Group tag, debbuild writes no Section field at all.
	assert.Contains(t, spec, "Group:          utils\n")
}

// The summary and the prose below it are separate everywhere, so that neither
// format repeats the synopsis in its extended description.
func TestDescriptionKeepsSummaryAndProseApart(t *testing.T) {
	for _, comp := range AllComponents {
		t.Run(comp.Name, func(t *testing.T) {
			require.NotEmpty(t, comp.LongDescription, "every component needs prose below the summary")
			assert.NotContains(t, comp.LongDescription, comp.Description,
				"the prose must not repeat the summary")
			// The Summary tag holds the summary, so the description is the prose alone.
			assert.Equal(t, comp.LongDescription, comp.description())
		})
	}
}

// A component without prose keeps the summary as its whole description, so the
// field is optional for a vendor building its own.
func TestDescriptionWithoutProse(t *testing.T) {
	comp := Component{Description: "summary"}
	assert.Equal(t, "summary", comp.description())
}

// TestIdentityOverride covers the vendor case: branding the package without
// touching the packaging rules.
func TestIdentityOverride(t *testing.T) {
	cfg := Config{
		Version:    "1.2.3",
		Arch:       "amd64",
		Maintainer: "The ACME Company",
		License:    "MIT",
		Homepage:   "https://acme.example",
		Section:    "net",
	}

	spec := fixtureSpec(t, cfg, Relations{})
	assert.Contains(t, spec, "Packager:       The ACME Company\n")
	assert.Contains(t, spec, "License:        MIT\n")
	assert.Contains(t, spec, "URL:            https://acme.example\n")
	assert.Contains(t, spec, "Group:          net\n")
}

// TestRelationsConflictsReplaces is the core of the vendor recipe: the virtual
// name in Provides, the concrete upstream name in Conflicts and Replaces, which
// rpm spells Obsoletes.
func TestRelationsConflictsReplaces(t *testing.T) {
	spec := fixtureSpec(t, Config{Version: "1.0.0"}, Relations{
		Provides:  []string{"opentelemetry-java-autoinstrumentation1"},
		Conflicts: []string{"opentelemetry-java-autoinstrumentation"},
		Replaces:  []string{"opentelemetry-java-autoinstrumentation"},
		Suggests:  []string{"opentelemetry-injector1"},
	})

	assert.Contains(t, spec, "Provides:       opentelemetry-java-autoinstrumentation1\n")
	assert.Contains(t, spec, "Conflicts:      opentelemetry-java-autoinstrumentation\n")
	assert.Contains(t, spec, "Suggests:       opentelemetry-injector1\n")

	debbuild, rpm := vendorBranches(t, spec)
	assert.Contains(t, debbuild, "Replaces:       opentelemetry-java-autoinstrumentation\n")
	assert.NotContains(t, debbuild, "Obsoletes:")
	assert.Contains(t, rpm, "Obsoletes:      opentelemetry-java-autoinstrumentation\n")
	assert.NotContains(t, rpm, "Replaces:")
}

// TestUpstreamComponentsDeclareNoDisplacement guards the additive claim: none
// of the shipped components displaces anything, so the new fields cannot alter
// their metadata.
func TestUpstreamComponentsDeclareNoDisplacement(t *testing.T) {
	for _, comp := range AllComponents {
		t.Run(comp.Name, func(t *testing.T) {
			assert.Empty(t, comp.Relations.Conflicts)
			assert.Empty(t, comp.Relations.Replaces)
		})
	}
}

// TestContentHelperAliases keeps the exported helpers and the in-repo
// unexported names interchangeable, so components read the same either way.
func TestContentHelperAliases(t *testing.T) {
	assert.Equal(t, configFile("s", "d"), ConfigFile("s", "d"))
	assert.Equal(t, regularFile("s", "d", 0o600), RegularFile("s", "d", 0o600))
	assert.Equal(t, directory("d"), Directory("d"))
	assert.Equal(t, tree("s", "d"), Tree("s", "d"))

	// The types carry the packaging semantics, so pin them too.
	assert.Equal(t, payload.TypeConfig, ConfigFile("s", "d").Type)
	assert.Equal(t, os.FileMode(0o644), ConfigFile("s", "d").Mode)
	assert.Equal(t, payload.TypeDir, Directory("d").Type)
	assert.Equal(t, os.FileMode(0o755), Directory("d").Mode)
	assert.Equal(t, payload.TypeTree, Tree("s", "d").Type)
}

// TestGenerateManPageArbitraryTemplate covers a vendor naming its man pages
// after its own packages rather than after opentelemetry-<component>.
func TestGenerateManPageArbitraryTemplate(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "acme-java.8.tmpl")
	require.NoError(t, os.WriteFile(tmpl, []byte("version @VERSION@ dated @DATE@\n"), 0o644))

	staging := t.TempDir()
	out, err := GenerateManPage(Config{Version: "9.9.9"}, staging, tmpl)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(staging, "acme-java.8.gz"), out)

	f, err := os.Open(out)
	require.NoError(t, err)
	defer f.Close()
	gr, err := gzip.NewReader(f)
	require.NoError(t, err)
	body, err := io.ReadAll(gr)
	require.NoError(t, err)

	assert.Contains(t, string(body), "version 9.9.9 dated ")
	assert.NotContains(t, string(body), "@VERSION@")
	assert.NotContains(t, string(body), "@DATE@")
}

// The page goes into the OBS source archive, which must be byte-identical for
// an unchanged component, so its date follows SOURCE_DATE_EPOCH, not the clock.
func TestGenerateManPageDateFollowsSourceDateEpoch(t *testing.T) {
	tmpl := filepath.Join(t.TempDir(), "acme-java.8.tmpl")
	require.NoError(t, os.WriteFile(tmpl, []byte("dated @DATE@\n"), 0o644))
	t.Setenv("SOURCE_DATE_EPOCH", "1700000000") // 2023-11-14

	render := func() []byte {
		out, err := GenerateManPage(Config{Version: "1.0.0"}, t.TempDir(), tmpl)
		require.NoError(t, err)
		body, err := os.ReadFile(out)
		require.NoError(t, err)
		return body
	}
	first := render()
	require.Equal(t, first, render())

	gr, err := gzip.NewReader(bytes.NewReader(first))
	require.NoError(t, err)
	text, err := io.ReadAll(gr)
	require.NoError(t, err)
	assert.Equal(t, "dated November 2023\n", string(text))
}

func TestGenerateManPageRejectsInvalidSourceDateEpoch(t *testing.T) {
	tmpl := filepath.Join(t.TempDir(), "acme-java.8.tmpl")
	require.NoError(t, os.WriteFile(tmpl, []byte("dated @DATE@\n"), 0o644))
	t.Setenv("SOURCE_DATE_EPOCH", "yesterday")

	_, err := GenerateManPage(Config{Version: "1.0.0"}, t.TempDir(), tmpl)
	require.ErrorContains(t, err, "SOURCE_DATE_EPOCH")
}

func TestGenerateManPageRejectsNonTemplate(t *testing.T) {
	_, err := GenerateManPage(Config{Version: "1.0.0"}, t.TempDir(), "/nowhere/acme-java.8")
	require.Error(t, err)
	assert.Contains(t, err.Error(), ".tmpl")
}

// TestNoticeFile checks the default still resolves to the repository layout,
// and that a caller can point it elsewhere.
func TestNoticeFile(t *testing.T) {
	cfg := Config{PackagingDir: "/src/repo/packaging"}
	assert.Equal(t, filepath.Join("/src/repo", "NOTICE"), cfg.noticeFile())

	cfg.NoticeFile = "/elsewhere/NOTICE"
	assert.Equal(t, "/elsewhere/NOTICE", cfg.noticeFile())
}

// TestReleaseIsThePackagingRevision checks the reason the field exists: the
// revision has to reach Release, because each format puts it somewhere
// different and neither place is the Version field.
func TestReleaseIsThePackagingRevision(t *testing.T) {
	spec := fixtureSpec(t, Config{Version: "4.2.13", Release: "2"}, Relations{})

	// Version stays clean: a hyphen here is illegal in an RPM Version.
	assert.Contains(t, spec, "Version:        4.2.13\n")
	assert.Contains(t, spec, "Release:        2\n")
}

// sourceComponent is a component that installs the single file src, so a test
// can hand the staging a source of its choosing.
func sourceComponent(src string) Component {
	return Component{
		Name:        "fixture",
		PackageName: "fixture-autoinstrumentation",
		Description: "Fixture package",
		Noarch:      true,
		ContentsFunc: func(Config) (Contents, func(), error) {
			return Contents{
				RegularFile(src, "/usr/lib/opentelemetry/fixture/agent.jar", 0o644),
			}, func() {}, nil
		},
	}
}

// A file source is a path, never a pattern or a directory: the staging copies
// exactly what it names, so a glob or a directory fails instead of picking
// whatever matches.
func TestStageRejectsPatternSources(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "agent-1.0.jar"), []byte("jar"), 0o644))

	for name, src := range map[string]string{
		"a glob":      filepath.Join(dir, "agent-*.jar"),
		"a directory": dir,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			err := StageOBS(Config{Version: "1.0.0", Arch: "amd64"}, sourceComponent(src), root, root)
			assert.Error(t, err)
		})
	}
}

// A file whose name holds glob metacharacters is a path like any other.
func TestStageTakesSourcesLiterally(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "agent-[1].jar")
	require.NoError(t, os.WriteFile(src, []byte("jar"), 0o644))

	root := t.TempDir()
	assert.NoError(t, StageOBS(Config{Version: "1.0.0", Arch: "amd64"}, sourceComponent(src), root, root))
}
