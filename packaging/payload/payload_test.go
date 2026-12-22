// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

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

	// A tree passing through directories the distribution owns:
	// /usr/share/man and man8 belong to the filesystem package.
	write("share/man/man8/vendor.8.gz", "man", 0o644)

	so := write("libotelinject.so", "so", 0o600)
	conf := write("injector.conf", "conf", 0o600)
	unmoded := write("unmoded", "x", 0o666)
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink("libotelinject.so", link))

	return Contents{
		Tree(treeDir, "/usr/lib/opentelemetry/nodejs"),
		Tree(filepath.Join(dir, "share"), "/usr/share"),
		RegularFile(write("register.js", "register", 0o600), "/usr/lib/opentelemetry/nodejs/register.js", 0o644),
		RegularFile(so, "/usr/lib/opentelemetry/injector/libotelinject.so", 0o755),
		RegularFile(unmoded, "/usr/lib/opentelemetry/injector/unmoded", 0),
		RegularFile(link, "/usr/lib/opentelemetry/injector/libotelinject-link.so", 0o755),
		ConfigFile(conf, "/etc/opentelemetry/injector/injector.conf"),
		Directory("/etc/opentelemetry/injector/conf.d"),
		RegularFile(so, "/usr/share/doc/opentelemetry-injector/README.md", 0o644),
		Symlink("../injector/libotelinject.so", "/usr/lib/opentelemetry/lib/libotelinject.so"),
	}
}

// A tree laid over the root directory installs what it holds, never the root:
// the directories on the way to its files are implicit, so the staging claims
// only those a package owns.
func TestExpandRootTree(t *testing.T) {
	root := t.TempDir()
	files := []string{"usr/lib/opentelemetry/acme/agent.jar", "etc/opentelemetry/acme/acme.conf"}
	for _, rel := range files {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
	}

	entries, err := Expand(Contents{Tree(root, "/")})
	require.NoError(t, err)

	kinds := map[string]Kind{}
	for _, e := range entries {
		assert.NotEqual(t, "/", e.Destination, "the root itself is never an entry")
		kinds[e.Destination] = e.Kind
	}
	for _, rel := range files {
		dst := "/" + rel
		assert.Equal(t, KindFile, kinds[dst], "%s", dst)
		for dir := filepath.Dir(dst); dir != "/"; dir = filepath.Dir(dir) {
			assert.Equal(t, KindImplicitDir, kinds[dir], "%s", dir)
		}
	}
}

func TestExpand(t *testing.T) {
	entries, err := Expand(payloadFixture(t))
	require.NoError(t, err)

	byDst := map[string]*Entry{}
	for i, e := range entries {
		byDst[e.Destination] = e
		if i > 0 {
			assert.Less(t, entries[i-1].sortKey(), e.sortKey(), "entries must be sorted")
		}
	}
	get := func(dst string) *Entry {
		e, ok := byDst[dst]
		require.True(t, ok, "%s missing from the payload", dst)
		return e
	}

	// Parents nobody declared are implicit, with mode 0755.
	assert.Equal(t, KindImplicitDir, get("/usr").Kind)
	assert.Equal(t, KindImplicitDir, get("/usr/lib/opentelemetry/injector").Kind)
	assert.Equal(t, fs.FileMode(0o755), get("/usr/lib/opentelemetry/injector").Mode)

	// A declared directory is explicit. A tree's directories are implicit,
	// leaving their claim to the caller, and keep their modes less the umask.
	assert.Equal(t, KindDir, get("/etc/opentelemetry/injector/conf.d").Kind)
	assert.Equal(t, KindImplicitDir, get("/usr/lib/opentelemetry/nodejs").Kind)
	assert.Equal(t, KindImplicitDir, get("/usr/share/man/man8").Kind)
	assert.Equal(t, 0o775|fs.ModeDir, get("/usr/lib/opentelemetry/nodejs/node_modules/pkg").Mode)
	assert.Equal(t, 0o700|fs.ModeDir, get("/usr/lib/opentelemetry/nodejs/empty").Mode)
	assert.Equal(t, fs.FileMode(0o664), get("/usr/lib/opentelemetry/nodejs/node_modules/pkg/index.js").Mode)

	// The declared mode wins over the source's; no mode takes the source's
	// less the umask.
	assert.Equal(t, fs.FileMode(0o755), get("/usr/lib/opentelemetry/injector/libotelinject.so").Mode)
	assert.Equal(t, fs.FileMode(0o664), get("/usr/lib/opentelemetry/injector/unmoded").Mode)

	// Symbolic links stay links, in a tree and as a file source.
	assert.Equal(t, KindSymlink, get("/usr/lib/opentelemetry/nodejs/node_modules/.bin/cli").Kind)
	assert.Equal(t, "../pkg/bin/cli", get("/usr/lib/opentelemetry/nodejs/node_modules/.bin/cli").Source)
	assert.Equal(t, KindSymlink, get("/usr/lib/opentelemetry/injector/libotelinject-link.so").Kind)
	assert.Equal(t, "libotelinject.so", get("/usr/lib/opentelemetry/injector/libotelinject-link.so").Source)

	assert.Equal(t, KindConfig, get("/etc/opentelemetry/injector/injector.conf").Kind)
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
			contents: Contents{{Type: Type(99), Destination: "/a"}},
			want:     "unsupported content type",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Expand(tt.contents)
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
		entries, err := Expand(contents)
		require.NoError(t, err)
		require.Len(t, entries, 3)
		assert.Equal(t, "/a", entries[0].Destination)
		assert.Equal(t, KindImplicitDir, entries[0].Kind)
		assert.Equal(t, "/a/d", entries[1].Destination)
		assert.Equal(t, KindDir, entries[1].Kind)
		assert.Equal(t, "/a/d/f", entries[2].Destination)
	}
}
