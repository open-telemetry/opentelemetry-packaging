// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/payload"
)

// ownedDirPrefixes lists project-owned trees that may be claimed in %files.
// Their distribution-owned parents must remain unclaimed to avoid conflicts.
var ownedDirPrefixes = []string{
	installDir,
	configDir,
}

// docDirParent is distribution-owned; only per-package children are claimed.
const docDirParent = "/usr/share/doc/"

// fileListFormat describes the %files dialect a staged file list is written in.
type fileListFormat struct {
	// attrs records ownership and mode on every line. rpmbuild needs them,
	// because the buildroot is not owned by root. debbuild turns each one
	// into a chown and chmod command in the postinst, so its lists leave them
	// out and carry the modes in the staged tree instead.
	attrs bool
	// configQualifiers writes the noreplace and missingok qualifiers after a
	// %config directive. Only rpm has them: dpkg treats every conffile as
	// noreplace already, and debbuild recognizes no qualifier at all.
	configQualifiers bool
}

var (
	rpmFileList = fileListFormat{attrs: true, configQualifiers: true}
	debFileList = fileListFormat{}
)

// Names of the file lists StageOBS writes beside the payload, one per package format.
// The unified spec (see obsspec.go) picks the one for the build it is running under.
const (
	RPMFileListSuffix = ".rpm.files"
	DEBFileListSuffix = ".deb.files"
)

// StageOBS stages a component's payload once under root and writes both of its file lists to filelistDir: <component>.rpm.files for rpmbuild, with the ownership and %config qualifiers it needs, and <component>.deb.files for debbuild, which declares no modes (dpkg takes them from the staged tree).
//
// The payload is the same for both formats, so one source archive serves the DEB and RPM repositories of an OBS package.
func StageOBS(cfg Config, comp Component, root, filelistDir string) error {
	return stageFormats(cfg, comp, root, filelistDir, []stagedList{
		{format: rpmFileList, name: comp.Name + RPMFileListSuffix},
		{format: debFileList, name: comp.Name + DEBFileListSuffix},
	})
}

// stagedList is one file list to write while staging.
type stagedList struct {
	format fileListFormat
	name   string
}

func stageFormats(cfg Config, comp Component, root, filelistDir string, lists []stagedList) error {
	contents, cleanup, err := comp.ContentsFunc(cfg)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return fmt.Errorf("staging contents for %s: %w", comp.Name, err)
	}

	if err := os.MkdirAll(filelistDir, 0o755); err != nil {
		return err
	}

	entries, err := payload.Expand(contents)
	if err != nil {
		return fmt.Errorf("expanding contents for %s: %w", comp.Name, err)
	}

	for i, list := range lists {
		// The payload is the same for every list, so only the first one writes the tree.
		write := i == 0

		var lines []string
		for _, e := range entries {
			line, err := stageContent(e, root, list.format, write)
			if err != nil {
				return fmt.Errorf("staging %s for %s: %w", e.Destination, comp.Name, err)
			}
			if line != "" {
				lines = append(lines, line)
			}
		}

		sort.Strings(lines)

		listPath := filepath.Join(filelistDir, list.name)
		body := strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(listPath, []byte(body), 0o644); err != nil {
			return fmt.Errorf("writing file list %s: %w", listPath, err)
		}

		fmt.Printf("Staged %s: %d entries -> %s\n", comp.Name, len(lines), listPath)
	}
	return nil
}

// stageContent writes a single entry under root and returns the %files
// line describing it, or an empty string when the entry needs no line.
// With write false it only returns the line, for a list over a tree already written.
func stageContent(e *payload.Entry, root string, format fileListFormat, write bool) (string, error) {
	target := filepath.Join(root, filepath.FromSlash(e.Destination))

	switch e.Kind {
	case payload.KindImplicitDir, payload.KindDir:
		if write {
			if err := os.MkdirAll(target, e.Mode); err != nil {
				return "", err
			}
		}
		// Distribution-owned parents must exist in the buildroot but remain
		// unclaimed; RPM permits unowned directories, though not unpackaged files.
		if e.Kind == payload.KindImplicitDir && !isOwnedDir(e.Destination) {
			return "", nil
		}
		return dirLine(e, format), nil
	case payload.KindSymlink:
		if write {
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			if err := os.Symlink(e.Source, target); err != nil && !os.IsExist(err) {
				return "", err
			}
		}
		// A symlink has no meaningful mode of its own in RPM.
		return filelistPath(e.Destination), nil
	case payload.KindConfig, payload.KindFile:
		if write {
			if err := copyStagedFile(e, target); err != nil {
				return "", err
			}
		}
		directive := ""
		if e.Kind == payload.KindConfig {
			directive = configDirective(format)
		}
		return fileLine(e, format, directive), nil
	default:
		return "", fmt.Errorf("unsupported entry kind %d", int(e.Kind))
	}
}

func copyStagedFile(e *payload.Entry, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := copyFile(e.Source, target); err != nil {
		return err
	}
	// copyFile preserves the source mode; the package mode is what counts.
	return os.Chmod(target, e.Mode)
}

func isOwnedDir(dst string) bool {
	clean := strings.TrimSuffix(dst, "/")
	for _, prefix := range ownedDirPrefixes {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	// A per-package documentation directory sits one level below a
	// distribution-owned parent, so it is matched by name rather than by tree.
	if dir, name := path.Split(clean); dir == docDirParent && strings.HasPrefix(name, "opentelemetry") {
		return true
	}
	return false
}

func dirLine(e *payload.Entry, format fileListFormat) string {
	return fileLine(e, format, "%dir")
}

// fileLine joins a %files directive, the attributes when the format records
// them, and the quoted path.
func fileLine(e *payload.Entry, format fileListFormat, directive string) string {
	var parts []string
	if directive != "" {
		parts = append(parts, directive)
	}
	if format.attrs {
		parts = append(parts, attr(e))
	}
	return strings.Join(append(parts, filelistPath(e.Destination)), " ")
}

// configDirective marks a configuration file, which every one of this
// project's is: kept on upgrade when the administrator changed it.
func configDirective(format fileListFormat) string {
	if !format.configQualifiers {
		return "%config"
	}
	return "%config(noreplace)"
}

// attr renders %attr. Every payload path is owned by root.
func attr(e *payload.Entry) string {
	return fmt.Sprintf("%%attr(%04o,root,root)", e.Mode.Perm())
}

// filelistPath quotes whitespace and doubles percent signs so RPM parses the
// destination as one literal %files path.
func filelistPath(dst string) string {
	clean := strings.TrimSuffix(dst, "/")
	if clean == "" {
		clean = "/"
	}
	escaped := strings.ReplaceAll(clean, "%", "%%")
	if strings.ContainsAny(escaped, " \t") {
		return `"` + escaped + `"`
	}
	return escaped
}
