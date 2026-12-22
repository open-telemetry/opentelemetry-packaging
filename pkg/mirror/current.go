// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// readCurrent retains the metadata bodies/ETags needed for backups and guarded
// writes, and parses the current package inventory without requesting packages.
// Signatures can temporarily straddle updates after an interrupted publication;
// the bucket indexes, rather than their signatures, record uploaded packages.
func readCurrent(ctx context.Context, bucket ObjectReader, snapshot *Snapshot) (map[string]Object, map[string]Package, error) {
	indexFile, err := snapshot.IndexFile()
	if err != nil {
		return nil, nil, err
	}
	rpm := snapshot.PackageExtension == ".rpm"
	current := make(map[string]Object)
	readNames := make(map[string]struct{})
	read := func(name string) error {
		if _, exists := readNames[name]; exists {
			return nil
		}
		readNames[name] = struct{}{}
		if err := validPath(name); err != nil {
			return err
		}
		object, err := bucket.Get(ctx, snapshot.Repository+"/"+name)
		if errors.Is(err, ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		// Publication uses this ETag for If-Match. Without it, replacing
		// existing metadata cannot be guarded against another writer.
		if object.ETag == "" {
			return fmt.Errorf("metadata %s has no ETag", name)
		}
		current[name] = object
		return nil
	}
	// Read the mutable entry point before following references to old RPM
	// indexes, whose names can differ from the new snapshot's indexes.
	if rpm {
		if err := read(indexFile); err != nil {
			return nil, nil, err
		}
	}
	names := slices.Sorted(maps.Keys(snapshot.Metadata))
	if rpm {
		// This generated file belongs in backups, even if the new snapshot
		// has not had its generated repo file added yet.
		names = append(names, rpmRepoFilename)
	}
	previous := make(map[string]Package)
	if rpm {
		if root, exists := current[indexFile]; exists {
			index, err := parseRPMIndex(root.Data)
			if err != nil {
				return nil, nil, err
			}
			for _, item := range index {
				name := item.Location.Href
				if err := read(name); err != nil {
					return nil, nil, err
				}
				object, exists := current[name]
				if !exists {
					return nil, nil, fmt.Errorf("current repomd.xml references missing metadata %s", name)
				}
				if err := checksum(object.Data, *item.Size, item.Checksum.Value); err != nil {
					return nil, nil, fmt.Errorf("current %s: %w", name, err)
				}
				if item.Type == "primary" {
					previous, err = parseRPMPackagesFromPrimaryXMLGzip(object.Data)
					if err != nil {
						return nil, nil, err
					}
				}
			}
		}
	}
	for _, name := range names {
		if err := read(name); err != nil {
			return nil, nil, err
		}
	}
	if !rpm {
		if index, exists := current[indexFile]; exists {
			var err error
			previous, err = debPackages(index.Data)
			if err != nil {
				return nil, nil, err
			}
		} else if _, exists := current["InRelease"]; exists {
			return nil, nil, errors.New("current InRelease exists but Packages is missing")
		} else if _, exists := current["Release"]; exists {
			return nil, nil, errors.New("current Release exists but Packages is missing")
		}
	}
	return current, previous, nil
}
