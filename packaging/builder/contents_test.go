// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/nfpm/v2/files"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// payloadFixture lays out a payload with what the real components stage: a
// tree with nested directories, a group-writable file and directory, symbolic
// links inside the tree and as a file source, a file declared without a mode,
// and files declared into the tree's destination.
func payloadFixture(t *testing.T) Contents {
	t.Helper()

	dir := t.TempDir()
	write := func(rel, content string, mode fs.FileMode) string {
		p := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), mode))
		// The modes on disk are what the payload takes, whatever the umask.
		require.NoError(t, os.Chmod(p, mode))
		return p
	}

	treeDir := filepath.Join(dir, "tree")
	write("tree/top.js", "top", 0o644)
	write("tree/node_modules/pkg/index.js", "index", 0o664)
	write("tree/node_modules/pkg/bin/cli", "cli", 0o775)
	require.NoError(t, os.Chmod(filepath.Join(treeDir, "node_modules", "pkg"), 0o775))
	require.NoError(t, os.MkdirAll(filepath.Join(treeDir, "node_modules", ".bin"), 0o755))
	require.NoError(t, os.Symlink("../pkg/bin/cli", filepath.Join(treeDir, "node_modules", ".bin", "cli")))
	require.NoError(t, os.MkdirAll(filepath.Join(treeDir, "empty"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(treeDir, "empty"), 0o700))

	so := write("libotelinject.so", "so", 0o600)
	conf := write("injector.conf", "conf", 0o600)
	unmoded := write("unmoded", "x", 0o666)
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink("libotelinject.so", link))

	return Contents{
		Tree(treeDir, nodejsInstallDir),
		RegularFile(write("register.js", "register", 0o600), nodejsInstallDir+"/register.js", 0o644),
		RegularFile(so, injectorInstallDir+"/libotelinject.so", 0o755),
		RegularFile(unmoded, injectorInstallDir+"/unmoded", 0),
		RegularFile(link, injectorInstallDir+"/libotelinject-link.so", 0o755),
		ConfigFile(conf, injectorConfigDir+"/injector.conf"),
		Directory(injectorConfigDir + "/conf.d"),
		RegularFile(so, "/usr/share/doc/opentelemetry-injector/README.md", 0o644),
		Symlink("../injector/libotelinject.so", installDir+"/lib/libotelinject.so"),
	}
}

// TestExpandMatchesNfpm compares expand with the nfpm preparation it replaced,
// for both packagers the staging used it for. It goes away with nfpm.
func TestExpandMatchesNfpm(t *testing.T) {
	contents := payloadFixture(t)

	got, err := expand(contents)
	require.NoError(t, err)

	kinds := map[string]entryKind{
		files.TypeFile:            entryFile,
		files.TypeConfigNoReplace: entryConfig,
		files.TypeDir:             entryDir,
		files.TypeImplicitDir:     entryImplicitDir,
		files.TypeSymlink:         entrySymlink,
	}

	for _, packager := range []string{"deb", "rpm"} {
		t.Run(packager, func(t *testing.T) {
			prepared, err := files.PrepareForPackager(nfpmContents(contents), stageUmask, packager, false, time.Now())
			require.NoError(t, err)
			require.Len(t, got, len(prepared))

			for i, want := range prepared {
				e := got[i]
				kind, ok := kinds[want.Type]
				require.True(t, ok, "unexpected nfpm type %q", want.Type)

				assert.Equal(t, strings.TrimSuffix(want.Destination, "/"), e.dst, "entry %d", i)
				assert.Equal(t, kind, e.kind, "kind of %s", e.dst)
				switch e.kind {
				case entryFile, entryConfig, entrySymlink:
					assert.Equal(t, want.Source, e.src, "source of %s", e.dst)
				}
				// nfpm gives a symbolic link the mode of whatever its target
				// resolves to from the working directory; staging ignores it.
				if e.kind != entrySymlink {
					assert.Equal(t, want.Mode(), e.mode, "mode of %s", e.dst)
				}
			}
		})
	}
}

func TestExpand(t *testing.T) {
	entries, err := expand(payloadFixture(t))
	require.NoError(t, err)

	byDst := map[string]*entry{}
	for i, e := range entries {
		byDst[e.dst] = e
		if i > 0 {
			assert.Less(t, entries[i-1].sortKey(), e.sortKey(), "entries must be sorted")
		}
	}
	get := func(dst string) *entry {
		e, ok := byDst[dst]
		require.True(t, ok, "%s missing from the payload", dst)
		return e
	}

	// Parents nobody declared are implicit, with mode 0755.
	assert.Equal(t, entryImplicitDir, get("/usr").kind)
	assert.Equal(t, entryImplicitDir, get(injectorInstallDir).kind)
	assert.Equal(t, fs.FileMode(0o755), get(injectorInstallDir).mode)

	// A declared directory, and the tree's own directories, are explicit,
	// with the tree keeping its modes less the umask.
	assert.Equal(t, entryDir, get(injectorConfigDir+"/conf.d").kind)
	assert.Equal(t, entryDir, get(nodejsInstallDir).kind)
	assert.Equal(t, 0o775|fs.ModeDir, get(nodejsInstallDir+"/node_modules/pkg").mode)
	assert.Equal(t, 0o700|fs.ModeDir, get(nodejsInstallDir+"/empty").mode)
	assert.Equal(t, fs.FileMode(0o664), get(nodejsInstallDir+"/node_modules/pkg/index.js").mode)

	// The declared mode wins over the source's; no mode takes the source's
	// less the umask.
	assert.Equal(t, fs.FileMode(0o755), get(injectorInstallDir+"/libotelinject.so").mode)
	assert.Equal(t, fs.FileMode(0o664), get(injectorInstallDir+"/unmoded").mode)

	// Symbolic links stay links, in a tree and as a file source.
	assert.Equal(t, entrySymlink, get(nodejsInstallDir+"/node_modules/.bin/cli").kind)
	assert.Equal(t, "../pkg/bin/cli", get(nodejsInstallDir+"/node_modules/.bin/cli").src)
	assert.Equal(t, entrySymlink, get(injectorInstallDir+"/libotelinject-link.so").kind)
	assert.Equal(t, "libotelinject.so", get(injectorInstallDir+"/libotelinject-link.so").src)

	assert.Equal(t, entryConfig, get(injectorConfigDir+"/injector.conf").kind)
}

func TestExpandRejects(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in-tree"), []byte("x"), 0o644))

	tests := []struct {
		name     string
		contents Contents
		want     string
	}{
		{
			name:     "two files at one path",
			contents: Contents{RegularFile(src, "/a/f", 0o644), ConfigFile(src, "/a/f")},
			want:     "already in the payload",
		},
		{
			name:     "a directory declared twice",
			contents: Contents{Directory("/a/d"), Directory("/a/d/")},
			want:     "already in the payload",
		},
		{
			name:     "a tree over a declared file",
			contents: Contents{RegularFile(src, "/a/in-tree", 0o644), Tree(dir, "/a")},
			want:     "already in the payload",
		},
		{
			name:     "a file as a parent directory",
			contents: Contents{RegularFile(src, "/a/f", 0o644), RegularFile(src, "/a/f/g", 0o644)},
			want:     "as a file",
		},
		{
			name:     "a missing source",
			contents: Contents{RegularFile(filepath.Join(dir, "missing"), "/a/f", 0o644)},
			want:     "no such file",
		},
		{
			name:     "a directory as a file source",
			contents: Contents{RegularFile(dir, "/a/f", 0o644)},
			want:     "use Tree",
		},
		{
			name:     "a tree with a mode",
			contents: Contents{{Type: TypeTree, Source: dir, Destination: "/a", Mode: 0o755}},
			want:     "must not set Mode",
		},
		{
			name:     "the root directory",
			contents: Contents{Directory("/")},
			want:     "root directory",
		},
		{
			name:     "an unknown type",
			contents: Contents{{Type: ContentType(99), Destination: "/a"}},
			want:     "unsupported content type",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := expand(tt.contents)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// A declared directory may come before or after the files inside it.
func TestExpandDirectoryOverImplicit(t *testing.T) {
	src := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0o644))

	for _, contents := range []Contents{
		{RegularFile(src, "/a/d/f", 0o644), Directory("/a/d")},
		{Directory("/a/d"), RegularFile(src, "/a/d/f", 0o644)},
	} {
		entries, err := expand(contents)
		require.NoError(t, err)
		require.Len(t, entries, 3)
		assert.Equal(t, "/a", entries[0].dst)
		assert.Equal(t, entryImplicitDir, entries[0].kind)
		assert.Equal(t, "/a/d", entries[1].dst)
		assert.Equal(t, entryDir, entries[1].kind)
		assert.Equal(t, "/a/d/f", entries[2].dst)
	}
}
