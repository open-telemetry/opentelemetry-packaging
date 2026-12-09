// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package payload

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

// TestExpandMatchesNfpm compares Expand with the nfpm preparation it replaced,
// for both packagers the staging used it for.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func TestExpandMatchesNfpm(t *testing.T) {
	assertMatchesNfpm(t, payloadFixture(t))
}

// A tree laid over the root directory installs what it holds, never the root.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func TestExpandRootTreeMatchesNfpm(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"usr/lib/opentelemetry/acme/agent.jar", "etc/opentelemetry/acme/acme.conf"} {
		p := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o644))
	}
	assertMatchesNfpm(t, Contents{Tree(root, "/")})
}

// assertMatchesNfpm checks that Expand gives the same paths, kinds, sources,
// and modes as nfpm's preparation of contents for each packager.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func assertMatchesNfpm(t *testing.T, contents Contents) {
	t.Helper()

	got, err := Expand(contents)
	require.NoError(t, err)

	kinds := map[string]Kind{
		files.TypeFile:            KindFile,
		files.TypeConfigNoReplace: KindConfig,
		files.TypeDir:             KindDir,
		files.TypeImplicitDir:     KindImplicitDir,
		files.TypeSymlink:         KindSymlink,
	}

	for _, packager := range []string{"deb", "rpm"} {
		t.Run(packager, func(t *testing.T) {
			prepared, err := files.PrepareForPackager(toNFPM(contents), Umask, packager, false, time.Now())
			require.NoError(t, err)
			require.Len(t, got, len(prepared))

			for i, want := range prepared {
				e := got[i]
				kind, ok := kinds[want.Type]
				require.True(t, ok, "unexpected nfpm type %q", want.Type)

				assert.Equal(t, strings.TrimSuffix(want.Destination, "/"), e.Destination, "entry %d", i)
				// nfpm claims a tree's directories unless they are on its
				// list of distribution directories; Expand leaves every one
				// implicit for the staging to decide, so a directory only
				// has to be a directory on both sides.
				if kind == KindDir || kind == KindImplicitDir {
					assert.True(t, e.IsDir(), "%s must be a directory", e.Destination)
				} else {
					assert.Equal(t, kind, e.Kind, "kind of %s", e.Destination)
				}
				switch e.Kind {
				case KindFile, KindConfig, KindSymlink:
					assert.Equal(t, want.Source, e.Source, "source of %s", e.Destination)
				}
				// nfpm gives a symbolic link the mode of whatever its target
				// resolves to from the working directory; staging ignores it.
				if e.Kind != KindSymlink {
					assert.Equal(t, want.Mode(), e.Mode, "mode of %s", e.Destination)
				}
			}
		})
	}
}

// toNFPM writes contents as the nfpm entries the builder's helpers used to
// build, for TestExpandMatchesNfpm.
//
// TODO(x1unix): Kept only for the nfpm build path; remove it together with nfpm (#209).
func toNFPM(contents Contents) files.Contents {
	types := map[Type]string{
		TypeFile:    files.TypeFile,
		TypeConfig:  files.TypeConfigNoReplace,
		TypeDir:     files.TypeDir,
		TypeTree:    files.TypeTree,
		TypeSymlink: files.TypeSymlink,
	}
	out := make(files.Contents, 0, len(contents))
	for _, c := range contents {
		fc := &files.Content{Type: types[c.Type], Source: c.Source, Destination: c.Destination}
		if c.Type != TypeTree {
			fc.FileInfo = &files.ContentFileInfo{Mode: c.Mode}
		}
		out = append(out, fc)
	}
	return out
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
