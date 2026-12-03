// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"encoding/hex"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
)

// backupConsistent prevents an interrupted metadata update from becoming a
// seemingly complete rollback point. Its old key can differ from the new pin
// after an intentional key rotation; the old metadata must verify together.
func backupConsistent(repo RepositoryPlan) bool {
	indexFile, err := repo.Snapshot.IndexFile()
	if err != nil {
		return false
	}
	metadata := repo.Current
	data := func(name string) []byte { return metadata[name].Data }
	keyName := "Release.key"
	if repo.Snapshot.PackageExtension == ".rpm" {
		keyName = "repodata/repomd.xml.key"
	}
	keys, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(data(keyName)))
	if err != nil || len(keys) != 1 {
		return false
	}
	oldSource := &Source{fingerprint: hex.EncodeToString(keys[0].PrimaryKey.Fingerprint)}
	keys, err = oldSource.keyring(data(keyName))
	if err != nil {
		return false
	}
	if repo.Snapshot.PackageExtension == ".deb" {
		return debBackupConsistent(keys, metadata)
	}
	return rpmBackupConsistent(keys, metadata, indexFile)
}

func debBackupConsistent(keys openpgp.EntityList, metadata map[string]Object) bool {
	data := func(name string) []byte { return metadata[name].Data }
	block, rest := clearsign.Decode(data("InRelease"))
	if block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return false
	}
	if _, err := block.VerifySignature(keys, nil); err != nil {
		return false
	}
	if verifyDetached(keys, data("Release"), data("Release.gpg")) != nil ||
		!equalRelease(block.Plaintext, data("Release")) {
		return false
	}
	hashes, err := releaseHashes(block.Plaintext)
	if err != nil {
		return false
	}
	for _, name := range []string{"Packages", "Packages.gz"} {
		hash, exists := hashes[name]
		if !exists || checksum(data(name), hash.Size, hash.SHA256) != nil {
			return false
		}
	}
	plain, err := gunzip(data("Packages.gz"))
	return err == nil && bytes.Equal(plain, data("Packages"))
}

func rpmBackupConsistent(keys openpgp.EntityList, metadata map[string]Object, indexFile string) bool {
	data := func(name string) []byte { return metadata[name].Data }
	if verifyDetached(keys, data(indexFile), data("repodata/repomd.xml.asc")) != nil {
		return false
	}
	index, err := parseRPMIndex(data(indexFile))
	if err != nil {
		return false
	}
	for _, item := range index {
		if checksum(data(item.Location.Href), *item.Size, item.Checksum.Value) != nil {
			return false
		}
	}
	return true
}
