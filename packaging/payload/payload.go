// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package payload describes what a package installs, and expands that
// description into the individual paths to stage.
//
// A component declares its payload as Contents: files, configuration files,
// directories, directory trees, and symbolic links. Expand walks the trees,
// resolves symbolic links, adds the parent directories nobody declared, and
// fills in the modes, giving one Entry per installed path. The result does not
// depend on the package format, so one expansion serves the DEB and the RPM
// file lists alike.
package payload

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
)

// Type says what a Content entry puts into a package payload.
type Type int

const (
	// TypeFile is a regular file copied from Source.
	TypeFile Type = iota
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

func (t Type) String() string {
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
		return fmt.Sprintf("Type(%d)", int(t))
	}
}

// Content is one entry of a package payload.
type Content struct {
	Type Type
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

// Umask is cleared from the modes a payload takes from disk: those of a
// tree's entries, and of a file declared without a mode. It removes the write
// permission for others and keeps the group's, the value the payloads have
// always been staged with.
const Umask = 0o02

// Kind is what a single expanded payload path is.
type Kind int

const (
	// KindFile is a regular file.
	KindFile Kind = iota
	// KindConfig is a configuration file.
	KindConfig
	// KindDir is a directory that was declared.
	KindDir
	// KindImplicitDir is a directory no entry declared: a parent of another
	// entry, or a directory a tree holds. It must exist in the staged tree,
	// but whether a package claims it is up to the caller, since a tree can
	// pass through directories the distribution owns, such as /usr/share/man.
	KindImplicitDir
	// KindSymlink is a symbolic link.
	KindSymlink
)

// Entry is one path of an expanded payload: one file, directory, or symbolic
// link, with every tree walked and every parent directory listed.
type Entry struct {
	Kind Kind
	// Source is the file to copy, or the target of a symbolic link.
	Source string
	// Destination is the absolute, clean installation path, without a
	// trailing slash.
	Destination string
	// Mode is the installed mode. A symbolic link has none.
	Mode fs.FileMode
}

// IsDir reports whether the entry is a directory, declared or implicit.
func (e *Entry) IsDir() bool { return e.Kind == KindDir || e.Kind == KindImplicitDir }

// sortKey orders a directory before everything inside it.
func (e *Entry) sortKey() string {
	if e.IsDir() {
		return e.Destination + "/"
	}
	return e.Destination
}

// Expand turns contents into the list of paths they install: trees walked,
// parent directories added, and modes resolved, sorted by destination with
// every directory before its contents.
//
// Two entries at one destination are an error, a tree's entries over an
// earlier one included, except where directories meet: a declared directory
// takes the place of an implicit one, and an implicit one leaves a declared
// directory in place.
func Expand(contents Contents) ([]*Entry, error) {
	paths := map[string]*Entry{}

	for _, c := range contents {
		if err := expandContent(paths, c); err != nil {
			return nil, fmt.Errorf("%s %s: %w", c.Type, c.Destination, err)
		}
	}

	entries := make([]*Entry, 0, len(paths))
	for _, e := range paths {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].sortKey() < entries[j].sortKey() })
	return entries, nil
}

func expandContent(paths map[string]*Entry, c *Content) error {
	dst := cleanDestination(c.Destination)
	// A tree may be laid over the root directory, which is never staged
	// itself; any other entry there would be the root.
	if dst == "/" && c.Type != TypeTree {
		return errors.New("destination must not be the root directory")
	}

	switch c.Type {
	case TypeDir:
		mode := c.Mode
		if mode == 0 {
			mode = 0o755
		}
		return add(paths, &Entry{Kind: KindDir, Destination: dst, Mode: mode})
	case TypeSymlink:
		return add(paths, &Entry{Kind: KindSymlink, Source: c.Source, Destination: dst})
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

func expandFile(paths map[string]*Entry, c *Content, dst string) error {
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
		return add(paths, &Entry{Kind: KindSymlink, Source: target, Destination: dst})
	}
	if info.IsDir() {
		return fmt.Errorf("source %s is a directory; use Tree", c.Source)
	}

	kind := KindFile
	if c.Type == TypeConfig {
		kind = KindConfig
	}
	mode := c.Mode
	if mode == 0 {
		mode = info.Mode() &^ Umask
	}
	return add(paths, &Entry{Kind: kind, Source: c.Source, Destination: dst, Mode: mode})
}

func expandTree(paths map[string]*Entry, src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := path.Join(dst, filepath.ToSlash(rel))
		if target == "/" {
			return nil
		}

		if d.Type()&fs.ModeSymlink != 0 {
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return add(paths, &Entry{Kind: KindSymlink, Source: filepath.ToSlash(link), Destination: target})
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		kind := KindFile
		if d.IsDir() {
			kind = KindImplicitDir
		}
		e := &Entry{Kind: kind, Destination: target, Mode: info.Mode() &^ Umask}
		if !d.IsDir() {
			e.Source = p
		}
		return add(paths, e)
	})
}

// add records e and the parent directories leading to it.
func add(paths map[string]*Entry, e *Entry) error {
	if err := addParents(paths, e.Destination); err != nil {
		return err
	}
	if present, ok := paths[e.Destination]; ok {
		switch {
		case e.Kind == KindImplicitDir && present.Kind == KindDir:
			// A directory a tree holds leaves a declared one in place.
			return nil
		case e.IsDir() && present.Kind == KindImplicitDir:
			// A directory, declared or found in a tree, takes the place of
			// an implicit one, the tree's bringing its mode from disk.
		default:
			// Any other overlap means two entries claim the same path.
			return fmt.Errorf("%s is already in the payload", e.Destination)
		}
	}
	paths[e.Destination] = e
	return nil
}

func addParents(paths map[string]*Entry, dst string) error {
	for dir := path.Dir(dst); dir != "/"; dir = path.Dir(dir) {
		present, ok := paths[dir]
		if !ok {
			paths[dir] = &Entry{Kind: KindImplicitDir, Destination: dir, Mode: 0o755}
			continue
		}
		if !present.IsDir() {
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
