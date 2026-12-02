// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

var errNoPrimary = errors.New("repomd.xml must list exactly one primary index")

type rpmChecksum struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type rpmLocation struct {
	Href string `xml:"href,attr"`
	Base string `xml:"http://www.w3.org/XML/1998/namespace base,attr"`
}

type rpmData struct {
	Type     string      `xml:"type,attr"`
	Checksum rpmChecksum `xml:"checksum"`
	Location rpmLocation `xml:"location"`
	Size     *int64      `xml:"size"`
}

type rpmIndex struct {
	XMLName xml.Name  `xml:"http://linux.duke.edu/metadata/repo repomd"`
	Data    []rpmData `xml:"data"`
}

// FetchRPM fetches and verifies a YUM/DNF repository. The origin's .repo file
// is deliberately excluded, because it points package managers at the origin.
func (s *Source) FetchRPM(ctx context.Context, repo string) (*Snapshot, error) {
	return s.snapshot(ctx, repo, s.fetchRPM)
}

func (s *Source) fetchRPM(ctx context.Context, repo string) (*Snapshot, error) {
	metadata := make(map[string][]byte)
	for _, name := range []string{"repodata/repomd.xml", "repodata/repomd.xml.asc", "repodata/repomd.xml.key"} {
		data, err := s.fetch(ctx, repo, name, nil)
		if err != nil {
			return nil, err
		}
		metadata[name] = data
	}
	keys, err := s.keyring(metadata["repodata/repomd.xml.key"])
	if err != nil {
		return nil, err
	}
	if err := verifyDetached(keys, metadata["repodata/repomd.xml"], metadata["repodata/repomd.xml.asc"]); err != nil {
		return nil, fmt.Errorf("%w: repomd.xml: %w", errInconsistent, err)
	}
	var index rpmIndex
	if err := xml.Unmarshal(metadata["repodata/repomd.xml"], &index); err != nil {
		return nil, fmt.Errorf("parsing repomd.xml: %w", err)
	}
	var primary []byte
	for _, item := range index.Data {
		name := item.Location.Href
		if err := validPath(name); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(name, "repodata/") || item.Location.Base != "" || !strings.HasSuffix(name, ".xml.gz") {
			return nil, fmt.Errorf("unsupported metadata location %q", name)
		}
		if _, exists := metadata[name]; exists {
			return nil, fmt.Errorf("duplicate metadata path %q", name)
		}
		if item.Checksum.Type != "sha256" || item.Size == nil || *item.Size < 0 {
			return nil, fmt.Errorf("%s: SHA256 checksum and size are required", name)
		}
		digest, err := sha256Digest(strings.TrimSpace(item.Checksum.Value))
		if err != nil {
			return nil, err
		}
		data, err := s.fetch(ctx, repo, name, func(data []byte) error {
			return checksum(data, *item.Size, digest)
		})
		if err != nil {
			return nil, err
		}
		metadata[name] = data
		if item.Type == "primary" {
			if primary != nil {
				return nil, errNoPrimary
			}
			primary = data
		}
	}
	if primary == nil {
		return nil, errNoPrimary
	}
	packages, err := rpmPackages(primary)
	if err != nil {
		return nil, err
	}
	return &Snapshot{Repository: repo, Metadata: metadata, Packages: packages}, nil
}

func rpmPackages(data []byte) (map[string]Package, error) {
	plain, err := gunzip(data)
	if err != nil {
		return nil, fmt.Errorf("primary.xml.gz: %w", err)
	}
	var index struct {
		XMLName xml.Name `xml:"http://linux.duke.edu/metadata/common metadata"`
		Count   *int     `xml:"packages,attr"`
		Entries []struct {
			Type     string      `xml:"type,attr"`
			Arch     string      `xml:"arch"`
			Checksum rpmChecksum `xml:"checksum"`
			Location rpmLocation `xml:"location"`
			Size     struct {
				Package int64 `xml:"package,attr"`
			} `xml:"size"`
		} `xml:"package"`
	}
	if err := xml.Unmarshal(plain, &index); err != nil {
		return nil, fmt.Errorf("parsing primary.xml: %w", err)
	}
	if index.Count == nil || *index.Count != len(index.Entries) {
		return nil, fmt.Errorf("primary.xml package count does not match its entries")
	}
	packages := make(map[string]Package)
	for _, item := range index.Entries {
		if item.Type != "rpm" || item.Arch == "src" || item.Arch == "nosrc" || item.Location.Base != "" || item.Checksum.Type != "sha256" {
			return nil, fmt.Errorf("unsupported RPM package entry %q", item.Location.Href)
		}
		entry, err := packageEntry(item.Location.Href, item.Size.Package, strings.TrimSpace(item.Checksum.Value), ".rpm")
		if err != nil {
			return nil, err
		}
		if err := addPackage(packages, entry); err != nil {
			return nil, err
		}
	}
	return packages, nil
}
