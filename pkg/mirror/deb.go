// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"pault.ag/go/debian/control"
)

// FetchDEB fetches and verifies a flat APT repository, restarting the fetch if
// OBS republishes its indexes partway through. Metadata bytes are preserved.
func (s *Source) FetchDEB(ctx context.Context, repo string) (*Snapshot, error) {
	return s.snapshot(ctx, repo, s.fetchDEB)
}

func (s *Source) fetchDEB(ctx context.Context, repo string) (*Snapshot, error) {
	metadata := make(map[string][]byte)
	for _, name := range []string{"InRelease", "Release", "Release.gpg", "Release.key"} {
		data, err := s.fetch(ctx, repo, name, nil)
		if err != nil {
			return nil, err
		}
		metadata[name] = data
	}
	keys, err := s.keyring(metadata["Release.key"])
	if err != nil {
		return nil, err
	}
	block, rest := clearsign.Decode(metadata["InRelease"])
	if block == nil || len(bytes.TrimSpace(rest)) != 0 || !bytes.HasPrefix(metadata["InRelease"], []byte("-----BEGIN PGP SIGNED MESSAGE-----")) {
		return nil, fmt.Errorf("invalid InRelease cleartext signature")
	}
	if _, err := block.VerifySignature(keys, nil); err != nil {
		return nil, fmt.Errorf("verifying InRelease: %w", err)
	}
	if err := verifyDetached(keys, metadata["Release"], metadata["Release.gpg"]); err != nil {
		// Release and its detached signature are separate mutable files.
		// A republish between the two requests can briefly mix revisions.
		return nil, fmt.Errorf("%w: Release: %w", errInconsistent, err)
	}
	if !equalRelease(block.Plaintext, metadata["Release"]) {
		return nil, fmt.Errorf("%w: InRelease and Release differ", errInconsistent)
	}
	hashes, err := releaseHashes(block.Plaintext)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Packages", "Packages.gz"} {
		entry, ok := hashes[name]
		if !ok {
			return nil, fmt.Errorf("InRelease has no SHA256 entry for %s", name)
		}
		data, err := s.fetch(ctx, repo, name, func(data []byte) error {
			return checksum(data, entry.Size, entry.SHA256)
		})
		if err != nil {
			return nil, err
		}
		metadata[name] = data
	}
	plain, err := gunzip(metadata["Packages.gz"])
	if err != nil {
		return nil, fmt.Errorf("Packages.gz: %w", err)
	}
	if !bytes.Equal(plain, metadata["Packages"]) {
		return nil, fmt.Errorf("%w: Packages and Packages.gz differ", errInconsistent)
	}
	packages, err := debPackages(metadata["Packages"])
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		Repository:       repo,
		PackageExtension: ".deb",
		Metadata:         metadata,
		Packages:         packages,
	}, nil
}

func releaseHashes(data []byte) (map[string]Package, error) {
	paragraphs, err := control.NewParagraphReader(bytes.NewReader(data), nil)
	if err != nil {
		return nil, err
	}
	paragraph, err := paragraphs.Next()
	if err != nil {
		return nil, fmt.Errorf("parsing Release: %w", err)
	}
	if _, err := paragraphs.Next(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("Release must contain one paragraph")
	}
	hashes := make(map[string]Package)
	for line := range strings.SplitSeq(paragraph.Values["SHA256"], "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid Release SHA256 entry %q", line)
		}
		digest, err := sha256Digest(fields[0])
		if err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("invalid Release size %q", fields[1])
		}
		name := strings.TrimPrefix(fields[2], "./")
		if err := validPath(name); err != nil {
			return nil, err
		}
		if _, exists := hashes[name]; exists {
			return nil, fmt.Errorf("duplicate Release checksum for %q", name)
		}
		hashes[name] = Package{Path: name, Size: size, SHA256: digest}
	}
	return hashes, nil
}

func debPackages(data []byte) (map[string]Package, error) {
	reader, err := control.NewParagraphReader(bytes.NewReader(data), nil)
	if err != nil {
		return nil, err
	}
	packages := make(map[string]Package)
	for {
		paragraph, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return packages, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parsing Packages: %w", err)
		}
		size, err := strconv.ParseInt(paragraph.Values["Size"], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid package size %q", paragraph.Values["Size"])
		}
		entry, err := packageEntry(paragraph.Values["Filename"], size, paragraph.Values["SHA256"], ".deb")
		if err != nil {
			return nil, err
		}
		if err := addPackage(packages, entry); err != nil {
			return nil, err
		}
	}
}
