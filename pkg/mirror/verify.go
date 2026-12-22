// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

const (
	publicKeyArmorBegin = "-----BEGIN PGP PUBLIC KEY BLOCK-----"
	publicKeyArmorEnd   = "-----END PGP PUBLIC KEY BLOCK-----"
	armorBegin          = "-----BEGIN "
	armorEnd            = "-----END "
)

func (s *Source) keyring(data []byte) (openpgp.EntityList, error) {
	// armor.Decode handles the public key headers but reads only one block.
	// Reject extra blocks before decoding: clients will trust the whole file.
	data = bytes.TrimSpace(data)
	if !bytes.HasPrefix(data, []byte(publicKeyArmorBegin)) ||
		!bytes.HasSuffix(data, []byte(publicKeyArmorEnd)) ||
		bytes.Count(data, []byte(armorBegin)) != 1 ||
		bytes.Count(data, []byte(armorEnd)) != 1 {
		return nil, fmt.Errorf("signing key file must contain one public key armor block")
	}
	block, err := armor.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("reading signing key armor: %w", err)
	}
	body, err := readMetadata(block.Body)
	if err != nil {
		return nil, err
	}
	packets := packet.NewReader(bytes.NewReader(body))
	// ReadEntity returns malformed/unsupported key errors that ReadKeyRing
	// would skip, and leaves a following primary key in the packet reader.
	key, err := openpgp.ReadEntity(packets)
	if err != nil {
		return nil, fmt.Errorf("reading signing key: %w", err)
	}
	if _, err := packets.Next(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("signing key file must contain exactly one primary key")
	}
	if key.PrivateKey != nil {
		return nil, fmt.Errorf("signing key file contains a private key")
	}
	for _, subkey := range key.Subkeys {
		if subkey.PrivateKey != nil {
			return nil, fmt.Errorf("signing key file contains a private subkey")
		}
	}
	if strings.EqualFold(hex.EncodeToString(key.PrimaryKey.Fingerprint), s.fingerprint) {
		return openpgp.EntityList{key}, nil
	}
	return nil, fmt.Errorf("signing key does not contain pinned fingerprint %s", s.fingerprint)
}

func verifyDetached(keys openpgp.EntityList, data, signature []byte) error {
	var err error
	if bytes.HasPrefix(signature, []byte("-----BEGIN PGP SIGNATURE-----")) {
		_, err = openpgp.CheckArmoredDetachedSignature(keys, bytes.NewReader(data), bytes.NewReader(signature), nil)
	} else {
		_, err = openpgp.CheckDetachedSignature(keys, bytes.NewReader(data), bytes.NewReader(signature), nil)
	}
	if err != nil {
		return fmt.Errorf("verifying signature: %w", err)
	}
	return nil
}

func checksum(data []byte, size int64, digest string) error {
	if int64(len(data)) != size || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return fmt.Errorf("%w: SHA256 or size mismatch", errInconsistent)
	}
	return nil
}

func packageEntry(name string, size int64, digest, extension string) (Package, error) {
	// OBS may prefix DEB filenames with ./; use a single canonical bucket key.
	name = strings.TrimPrefix(name, "./")
	if err := validPath(name); err != nil {
		return Package{}, err
	}
	if !strings.HasSuffix(name, extension) || !strings.Contains(name, "/") || size <= 0 {
		return Package{}, fmt.Errorf("invalid package path or size: %q (%d)", name, size)
	}
	digest, err := sha256Digest(digest)
	if err != nil {
		return Package{}, fmt.Errorf("%s: %w", name, err)
	}
	return Package{Path: name, Size: size, SHA256: digest}, nil
}

func sha256Digest(digest string) (string, error) {
	decoded, err := hex.DecodeString(digest)
	if err != nil || len(decoded) != sha256.Size {
		return "", fmt.Errorf("invalid SHA256 checksum %q", digest)
	}
	return strings.ToLower(digest), nil
}

func addPackage(packages map[string]Package, entry Package) error {
	if _, exists := packages[entry.Path]; exists {
		return fmt.Errorf("duplicate package path %q", entry.Path)
	}
	packages[entry.Path] = entry
	return nil
}

func gunzip(data []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	decoded, err := readMetadata(r)
	if err != nil {
		return nil, fmt.Errorf("decompressing metadata: %w", err)
	}
	return decoded, nil
}

func equalRelease(a, b []byte) bool {
	// Cleartext signatures canonicalize line endings and omit the final newline.
	normalize := func(data []byte) []byte {
		return bytes.TrimRight(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), "\n")
	}
	return bytes.Equal(normalize(a), normalize(b))
}
