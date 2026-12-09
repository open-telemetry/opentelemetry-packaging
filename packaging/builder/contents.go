// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ContentType says what a Content entry puts into a package payload.
type ContentType int

const (
	// TypeFile is a regular file copied from Source.
	TypeFile ContentType = iota
	// TypeConfig is a configuration file copied from Source, kept on upgrade
	// when the administrator changed it: %config(noreplace) in an RPM, a
	// conffile in a DEB.
	TypeConfig
	// TypeDir is an empty directory the package owns.
	TypeDir
	// TypeTree is the directory Source, copied recursively to Destination.
	// Every file, directory, and symbolic link in it keeps the mode it has on
	// disk, less the staging umask.
	TypeTree
	// TypeSymlink is a symbolic link pointing at Source.
	TypeSymlink
)

func (t ContentType) String() string {
	switch t {
	case TypeFile:
		return "file"
	case TypeConfig:
		return "config"
	case TypeDir:
		return "dir"
	case TypeTree:
		return "tree"
	case TypeSymlink:
		return "symlink"
	default:
		return fmt.Sprintf("ContentType(%d)", int(t))
	}
}

// Content is one entry of a package payload.
type Content struct {
	Type ContentType
	// Source is the file or tree to copy, or the target of a symbolic link.
	Source string
	// Destination is the absolute path the entry is installed at.
	Destination string
	// Mode is the installed mode of a file or directory. Zero takes the mode
	// of Source, less the staging umask, for a file, and 0755 for a directory.
	// A tree takes its modes from disk, so it must leave Mode zero.
	Mode fs.FileMode
}

// Contents is the payload of a package.
type Contents []*Content

// ConfigFile creates a Content entry for a configuration file, installed with
// mode 0644.
func ConfigFile(src, dst string) *Content {
	return &Content{Type: TypeConfig, Source: src, Destination: dst, Mode: 0o644}
}

// RegularFile creates a Content entry for a regular file.
func RegularFile(src, dst string, mode os.FileMode) *Content {
	return &Content{Type: TypeFile, Source: src, Destination: dst, Mode: mode}
}

// Directory creates a Content entry for an empty directory.
func Directory(dst string) *Content {
	return &Content{Type: TypeDir, Destination: dst, Mode: 0o755}
}

// Tree creates a Content entry that includes an entire directory tree.
func Tree(src, dst string) *Content {
	return &Content{Type: TypeTree, Source: src, Destination: dst}
}

// Symlink creates a Content entry for a symbolic link at dst pointing at target.
func Symlink(target, dst string) *Content {
	return &Content{Type: TypeSymlink, Source: target, Destination: dst}
}

// stageUmask is cleared from the modes a payload takes from disk: those of a
// tree's entries, and of a file declared without a mode. It removes the
// write permission for others and keeps the group's, the same value the
// payloads have always been staged with.
const stageUmask = 0o02

// entryKind is what a single expanded payload path is.
type entryKind int

const (
	entryFile entryKind = iota
	entryConfig
	entryDir
	// entryImplicitDir is a parent directory no entry declared. It must exist
	// in the staged tree, and the package claims it only when it lies in a
	// tree the project owns (see isOwnedDir).
	entryImplicitDir
	entrySymlink
)

// entry is one path of an expanded payload: one file, directory, or symbolic
// link, with every tree walked and every parent directory listed.
type entry struct {
	kind entryKind
	// src is the file to copy, or the target of a symbolic link.
	src string
	// dst is the absolute, clean installation path, without a trailing slash.
	dst  string
	mode fs.FileMode
}

func (e *entry) isDir() bool { return e.kind == entryDir || e.kind == entryImplicitDir }

// sortKey orders a directory before everything inside it.
func (e *entry) sortKey() string {
	if e.isDir() {
		return strings.TrimSuffix(e.dst, "/") + "/"
	}
	return e.dst
}

// expand turns contents into the list of paths they install: trees walked,
// parent directories added, and modes resolved, sorted by destination with
// every directory before its contents.
//
// Two entries at one destination are an error, except that a declared
// directory takes the place of a parent directory added implicitly.
func expand(contents Contents) ([]*entry, error) {
	paths := map[string]*entry{}

	for _, c := range contents {
		if err := expandContent(paths, c); err != nil {
			return nil, fmt.Errorf("%s %s: %w", c.Type, c.Destination, err)
		}
	}

	entries := make([]*entry, 0, len(paths))
	for _, e := range paths {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].sortKey() < entries[j].sortKey() })
	return entries, nil
}

func expandContent(paths map[string]*entry, c *Content) error {
	dst := cleanDestination(c.Destination)
	if dst == "/" {
		return errors.New("destination must not be the root directory")
	}

	switch c.Type {
	case TypeDir:
		mode := c.Mode
		if mode == 0 {
			mode = 0o755
		}
		return add(paths, &entry{kind: entryDir, dst: dst, mode: mode})
	case TypeSymlink:
		return add(paths, &entry{kind: entrySymlink, src: c.Source, dst: dst})
	case TypeFile, TypeConfig:
		return expandFile(paths, c, dst)
	case TypeTree:
		if c.Mode != 0 {
			return errors.New("a tree takes its modes from disk and must not set Mode")
		}
		return expandTree(paths, c.Source, dst)
	default:
		return fmt.Errorf("unsupported content type %d", int(c.Type))
	}
}

func expandFile(paths map[string]*entry, c *Content, dst string) error {
	info, err := os.Lstat(c.Source)
	if err != nil {
		return err
	}
	// A source that is itself a symbolic link is packaged as the link.
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := os.Readlink(c.Source)
		if err != nil {
			return err
		}
		return add(paths, &entry{kind: entrySymlink, src: target, dst: dst})
	}
	if info.IsDir() {
		return fmt.Errorf("source %s is a directory; use Tree", c.Source)
	}

	kind := entryFile
	if c.Type == TypeConfig {
		kind = entryConfig
	}
	mode := c.Mode
	if mode == 0 {
		mode = info.Mode() &^ stageUmask
	}
	return add(paths, &entry{kind: kind, src: c.Source, dst: dst, mode: mode})
}

func expandTree(paths map[string]*entry, src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := path.Join(dst, filepath.ToSlash(rel))

		if d.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return add(paths, &entry{kind: entrySymlink, src: filepath.ToSlash(link), dst: target})
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		kind := entryFile
		if d.IsDir() {
			kind = entryDir
		}
		e := &entry{kind: kind, dst: target, mode: info.Mode() &^ stageUmask}
		if !d.IsDir() {
			e.src = p
		}
		return add(paths, e)
	})
}

// add records e and the parent directories leading to it.
func add(paths map[string]*entry, e *entry) error {
	if err := addParents(paths, e.dst); err != nil {
		return err
	}
	if present, ok := paths[e.dst]; ok {
		// A declared directory takes the place of an implicit one; any other
		// overlap means two entries claim the same path.
		if !(e.kind == entryDir && present.kind == entryImplicitDir) {
			return fmt.Errorf("%s is already in the payload", e.dst)
		}
	}
	paths[e.dst] = e
	return nil
}

func addParents(paths map[string]*entry, dst string) error {
	for dir := path.Dir(dst); dir != "/"; dir = path.Dir(dir) {
		present, ok := paths[dir]
		if !ok {
			paths[dir] = &entry{kind: entryImplicitDir, dst: dir, mode: 0o755}
			continue
		}
		if !present.isDir() {
			return fmt.Errorf("parent directory %s is already in the payload as a file", dir)
		}
	}
	return nil
}

// cleanDestination makes a destination absolute and clean, without a
// trailing slash.
func cleanDestination(dst string) string {
	return path.Clean("/" + filepath.ToSlash(dst))
}
