// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"text/template"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/*.tmpl
var fixtureFiles embed.FS

var fixtureTemplates = template.Must(template.New("metadata").Option("missingkey=error").ParseFS(fixtureFiles, "testdata/*.tmpl"))

func renderFixture(t *testing.T, name string, data any) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, fixtureTemplates.ExecuteTemplate(&buf, name, data))
	return buf.String()
}

func testKey(t *testing.T) *openpgp.Entity {
	t.Helper()
	key, err := openpgp.NewEntity("Mirror test", "", "mirror@example.org", &packet.Config{
		Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519, DefaultHash: crypto.SHA256,
	})
	require.NoError(t, err)
	return key
}

func publicKey(t *testing.T, key *openpgp.Entity) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	require.NoError(t, err)
	require.NoError(t, key.Serialize(w))
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func signature(t *testing.T, key *openpgp.Entity, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, openpgp.ArmoredDetachSign(&buf, key, bytes.NewReader(body), nil))
	return buf.Bytes()
}

func compressed(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, err := w.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func signRelease(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
	t.Helper()
	release := files["Release"]
	files["Release.gpg"] = signature(t, key, release)
	var buf bytes.Buffer
	w, err := clearsign.Encode(&buf, key.PrivateKey, nil)
	require.NoError(t, err)
	_, err = w.Write(release)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	files["InRelease"] = buf.Bytes()
}

func debFixture(t *testing.T, key *openpgp.Entity) map[string][]byte {
	t.Helper()
	packages := renderFixture(t, "Packages.tmpl", struct {
		SHA256 string
	}{
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("package"))),
	})
	files := map[string][]byte{
		"Release.key": publicKey(t, key),
		"Packages":    []byte(packages),
		"Packages.gz": compressed(t, packages),
	}
	files["Release"] = []byte(renderFixture(t, "Release.tmpl", struct {
		PackagesSHA256 [32]byte
		PackagesSize   int
		GzipSHA256     [32]byte
		GzipSize       int
	}{
		PackagesSHA256: sha256.Sum256(files["Packages"]),
		PackagesSize:   len(files["Packages"]),
		GzipSHA256:     sha256.Sum256(files["Packages.gz"]),
		GzipSize:       len(files["Packages.gz"]),
	}))
	signRelease(t, key, files)
	return files
}

func rpmFixture(t *testing.T, key *openpgp.Entity) map[string][]byte {
	t.Helper()
	files := map[string][]byte{"repodata/repomd.xml.key": publicKey(t, key)}
	var entries []rpmData
	for _, kind := range []string{"primary", "filelists", "other"} {
		body := "<metadata/>"
		if kind == "primary" {
			body = renderFixture(t, "primary.xml.tmpl", struct {
				SHA256 string
			}{
				SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("package"))),
			})
		}
		data := compressed(t, body)
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		name := "repodata/" + digest + "-" + kind + ".xml.gz"
		files[name] = data
		entries = append(entries, rpmData{
			Type: kind,
			Checksum: rpmChecksum{
				Type:  "sha256",
				Value: digest,
			},
			Size: new(int64(len(data))),
			Location: rpmLocation{
				Href: name,
			},
		})
	}
	files["repodata/repomd.xml"] = []byte(renderFixture(t, "repomd.xml.tmpl", entries))
	files["repodata/repomd.xml.asc"] = signature(t, key, files["repodata/repomd.xml"])
	return files
}

func repositoryFiles(repo string, files map[string][]byte) map[string][]byte {
	paths := make(map[string][]byte)
	for name, data := range files {
		paths["/"+repo+"/"+name] = data
	}
	return paths
}

// TestVerifiedSnapshots checks DEB and RPM signature verification, parsed package inventories, and byte-for-byte metadata preservation.
func TestVerifiedSnapshots(t *testing.T) {
	tests := []struct {
		repository  string
		fixture     func(*testing.T, *openpgp.Entity) map[string][]byte
		fetch       func(*Source, context.Context, string) (*Snapshot, error)
		packagePath string
		extension   string
		indexFile   string
	}{
		{
			repository:  "debian",
			fixture:     debFixture,
			fetch:       (*Source).FetchDEB,
			packagePath: "amd64/example_1.0-1.1_amd64.deb",
			extension:   ".deb",
			indexFile:   "Packages",
		},
		{
			repository:  "ubuntu",
			fixture:     debFixture,
			fetch:       (*Source).FetchDEB,
			packagePath: "amd64/example_1.0-1.1_amd64.deb",
			extension:   ".deb",
			indexFile:   "Packages",
		},
		{
			repository:  "rpm",
			fixture:     rpmFixture,
			fetch:       (*Source).FetchRPM,
			packagePath: "x86_64/example-1.0-1.1.x86_64.rpm",
			extension:   ".rpm",
			indexFile:   "repodata/repomd.xml",
		},
	}
	for _, tt := range tests {
		t.Run(tt.repository, func(t *testing.T) {
			key := testKey(t)
			files := tt.fixture(t, key)
			server := serveFiles(t, repositoryFiles(tt.repository, files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			snapshot, err := tt.fetch(s, t.Context(), tt.repository)
			require.NoError(t, err)
			require.Equal(t, tt.repository, snapshot.Repository)
			require.Equal(t, tt.extension, snapshot.PackageExtension)
			indexFile, err := snapshot.IndexFile()
			require.NoError(t, err)
			require.Equal(t, tt.indexFile, indexFile)
			require.Equal(t, files, snapshot.Metadata, "preserve every metadata file byte for byte")
			require.Equal(t, map[string]Package{tt.packagePath: {
				Path:   tt.packagePath,
				Size:   7,
				SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("package"))),
			}}, snapshot.Packages)
		})
	}
}

// TestSnapshotVerificationFailures rejects wrong keys, extra keys, tampered signatures, and corrupt indexes without exposing a partial snapshot.
func TestSnapshotVerificationFailures(t *testing.T) {
	type fixture struct {
		key         *openpgp.Entity
		files       map[string][]byte
		fingerprint string
	}
	repositories := []struct {
		name        string
		fixture     func(*testing.T, *openpgp.Entity) map[string][]byte
		fetch       func(*Source, context.Context, string) (*Snapshot, error)
		keyName     string
		entryName   string
		signature   string
		indexSuffix string
	}{
		{
			name:        "debian",
			fixture:     debFixture,
			fetch:       (*Source).FetchDEB,
			keyName:     "Release.key",
			entryName:   "Release",
			signature:   "Release.gpg",
			indexSuffix: "Packages",
		},
		{
			name:        "rpm",
			fixture:     rpmFixture,
			fetch:       (*Source).FetchRPM,
			keyName:     "repodata/repomd.xml.key",
			entryName:   "repodata/repomd.xml",
			signature:   "repodata/repomd.xml.asc",
			indexSuffix: "-filelists.xml.gz",
		},
	}
	for _, repo := range repositories {
		failures := []struct {
			name   string
			mutate func(*testing.T, *fixture)
		}{
			{
				name: "wrong pin",
				mutate: func(_ *testing.T, f *fixture) {
					f.fingerprint = testFingerprint
				},
			},
			{
				name: "extra key in bundle",
				mutate: func(t *testing.T, f *fixture) {
					f.files[repo.keyName] = append(f.files[repo.keyName], publicKey(t, testKey(t))...)
				},
			},
			{
				name: "extra key in same armor block",
				mutate: func(t *testing.T, f *fixture) {
					var buf bytes.Buffer
					w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
					require.NoError(t, err)
					require.NoError(t, f.key.Serialize(w))
					require.NoError(t, testKey(t).Serialize(w))
					require.NoError(t, w.Close())
					f.files[repo.keyName] = buf.Bytes()
				},
			},
			{
				name: "wrong signer in key bundle",
				mutate: func(t *testing.T, f *fixture) {
					other := testKey(t)
					f.files[repo.keyName] = append(f.files[repo.keyName], publicKey(t, other)...)
					f.files[repo.signature] = signature(t, other, f.files[repo.entryName])
				},
			},
			{
				name: "bad signature",
				mutate: func(_ *testing.T, f *fixture) {
					f.files[repo.entryName] = append(f.files[repo.entryName], []byte("tampered")...)
				},
			},
			{
				name: "bad metadata",
				mutate: func(t *testing.T, f *fixture) {
					name := fixtureIndex(t, f.files, repo.indexSuffix)
					f.files[name] = []byte("corrupt")
				},
			},
		}
		for _, failure := range failures {
			t.Run(repo.name+"/"+failure.name, func(t *testing.T) {
				key := testKey(t)
				f := fixture{
					key:         key,
					files:       repo.fixture(t, key),
					fingerprint: hex.EncodeToString(key.PrimaryKey.Fingerprint),
				}
				failure.mutate(t, &f)
				server := serveFiles(t, repositoryFiles(repo.name, f.files))
				s := sourceForTest(t, server.URL, server.URL)
				s.fingerprint = f.fingerprint
				snapshot, err := repo.fetch(s, t.Context(), repo.name)
				require.Error(t, err)
				require.Nil(t, snapshot, "never expose partially verified metadata")
			})
		}
	}
}

func fixtureIndex(t *testing.T, files map[string][]byte, suffix string) string {
	t.Helper()
	var matches []string
	for name := range files {
		if strings.HasSuffix(name, suffix) {
			matches = append(matches, name)
		}
	}
	require.Len(t, matches, 1, "fixture must contain exactly one matching index")
	return matches[0]
}

// TestSnapshotRestarts checks bounded whole-repository retries when metadata is republished during a fetch.
func TestSnapshotRestarts(t *testing.T) {
	repositories := []struct {
		name        string
		fixture     func(*testing.T, *openpgp.Entity) map[string][]byte
		fetch       func(*Source, context.Context, string) (*Snapshot, error)
		entryPoint  string
		indexSuffix string
	}{
		{
			name:        "debian",
			fixture:     debFixture,
			fetch:       (*Source).FetchDEB,
			entryPoint:  "InRelease",
			indexSuffix: "Packages",
		},
		{
			name:        "rpm",
			fixture:     rpmFixture,
			fetch:       (*Source).FetchRPM,
			entryPoint:  "repodata/repomd.xml",
			indexSuffix: "-primary.xml.gz",
		},
	}
	outcomes := []struct {
		name    string
		recover bool
		wantErr error
	}{
		{
			name:    "persistent inconsistency",
			recover: false,
			wantErr: errInconsistent,
		},
		{
			name:    "recovers after restart",
			recover: true,
			wantErr: nil,
		},
	}
	for _, repo := range repositories {
		for _, outcome := range outcomes {
			t.Run(repo.name+"/"+outcome.name, func(t *testing.T) {
				key := testKey(t)
				files := repo.fixture(t, key)
				index := fixtureIndex(t, files, repo.indexSuffix)
				starts := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					name := strings.TrimPrefix(r.URL.Path, "/"+repo.name+"/")
					if name == repo.entryPoint {
						starts++
					}
					if name == index && (!outcome.recover || starts == 1) {
						fmt.Fprint(w, "republished")
						return
					}
					data, ok := files[name]
					if !ok {
						t.Errorf("unexpected request for %s", name)
						http.NotFound(w, r)
						return
					}
					_, _ = w.Write(data)
				}))
				t.Cleanup(server.Close)
				s := sourceForTest(t, server.URL, server.URL)
				s.Retries = 1
				s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
				snapshot, err := repo.fetch(s, t.Context(), repo.name)
				require.ErrorIs(t, err, outcome.wantErr)
				require.Equal(t, outcome.recover, snapshot != nil)
				require.Equal(t, 2, starts, "restart the whole repository, bounded by Retries")
			})
		}
	}
}

// TestDEBBinaryDetachedSignature checks that Release.gpg can contain a binary OpenPGP detached signature.
func TestDEBBinaryDetachedSignature(t *testing.T) {
	key := testKey(t)
	files := debFixture(t, key)
	var sig bytes.Buffer
	require.NoError(t, openpgp.DetachSign(&sig, key, bytes.NewReader(files["Release"]), nil))
	files["Release.gpg"] = sig.Bytes()
	server := serveFiles(t, repositoryFiles("debian", files))
	s := sourceForTest(t, server.URL, server.URL)
	s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
	_, err := s.FetchDEB(t.Context(), "debian")
	require.NoError(t, err)
}

// TestRPMMetadataValidation rejects invalid repomd roots, primary-index counts, metadata paths, checksum types, and missing sizes.
func TestRPMMetadataValidation(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(string) string
	}{
		{
			name: "no primary",
			mutate: func(index string) string {
				return strings.ReplaceAll(index, `type="primary"`, `type="other"`)
			},
		},
		{
			name: "multiple primary",
			mutate: func(index string) string {
				return strings.ReplaceAll(index, `type="filelists"`, `type="primary"`)
			},
		},
		{
			name: "path traversal",
			mutate: func(index string) string {
				return strings.ReplaceAll(index, `href="repodata/`, `href="../repodata/`)
			},
		},
		{
			name: "external base",
			mutate: func(index string) string {
				return strings.ReplaceAll(index, `<location `, `<location xml:base="https://other.example/" `)
			},
		},
		{
			name: "wrong checksum type",
			mutate: func(index string) string {
				return strings.ReplaceAll(index, `type="sha256"`, `type="sha1"`)
			},
		},
		{
			name: "missing size",
			mutate: func(index string) string {
				return strings.ReplaceAll(strings.ReplaceAll(index, "<size>", "<other-size>"), "</size>", "</other-size>")
			},
		},
		{
			name: "wrong root",
			mutate: func(string) string {
				return "<wrong/>"
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := testKey(t)
			files := rpmFixture(t, key)
			index := []byte(tt.mutate(string(files["repodata/repomd.xml"])))
			files["repodata/repomd.xml"] = index
			files["repodata/repomd.xml.asc"] = signature(t, key, index)
			server := serveFiles(t, repositoryFiles("rpm", files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			snapshot, err := s.FetchRPM(t.Context(), "rpm")
			require.Error(t, err)
			require.Nil(t, snapshot)
		})
	}
}

// TestDEBSignedMetadataConsistency rejects mismatched signed releases, missing checksums, and corrupt or inconsistent compressed indexes.
func TestDEBSignedMetadataConsistency(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *openpgp.Entity, map[string][]byte)
	}{
		{
			name: "different Release",
			mutate: func(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
				files["Release"] = append([]byte("Label: another release\n"), files["Release"]...)
				files["Release.gpg"] = signature(t, key, files["Release"])
			},
		},
		{
			name: "bad InRelease",
			mutate: func(_ *testing.T, _ *openpgp.Entity, files map[string][]byte) {
				files["InRelease"] = bytes.Replace(files["InRelease"], []byte("Origin: test"), []byte("Origin: fake"), 1)
			},
		},
		{
			name: "missing checksum",
			mutate: func(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
				files["Release"] = bytes.ReplaceAll(files["Release"], []byte("Packages.gz"), []byte("Other.gz"))
				signRelease(t, key, files)
			},
		},
		{
			name: "invalid checksum",
			mutate: func(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
				files["Release"] = []byte("SHA256:\n invalid 1 Packages\n")
				signRelease(t, key, files)
			},
		},
		{
			name: "bad gzip",
			mutate: func(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
				replaceDEBGzip(t, key, files, []byte("not gzip"))
			},
		},
		{
			name: "different gzip",
			mutate: func(t *testing.T, key *openpgp.Entity, files map[string][]byte) {
				replaceDEBGzip(t, key, files, compressed(t, "different index"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := testKey(t)
			files := debFixture(t, key)
			tt.mutate(t, key, files)
			server := serveFiles(t, repositoryFiles("debian", files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			snapshot, err := s.FetchDEB(t.Context(), "debian")
			require.Error(t, err)
			require.Nil(t, snapshot)
		})
	}
}

func replaceDEBGzip(t *testing.T, key *openpgp.Entity, files map[string][]byte, data []byte) {
	t.Helper()
	oldEntry := fmt.Sprintf("%x %d Packages.gz", sha256.Sum256(files["Packages.gz"]), len(files["Packages.gz"]))
	newEntry := fmt.Sprintf("%x %d Packages.gz", sha256.Sum256(data), len(data))
	files["Release"] = bytes.ReplaceAll(files["Release"], []byte(oldEntry), []byte(newEntry))
	files["Packages.gz"] = data
	signRelease(t, key, files)
}

// TestPackageIndexValidation rejects unsafe package paths, invalid hashes and sizes, duplicate DEB entries, and unsupported RPM index entries.
func TestPackageIndexValidation(t *testing.T) {
	digest := strings.Repeat("a", 64)
	validDEB := "Filename: amd64/example.deb\nSize: 7\nSHA256: " + digest + "\n\n"
	validRPM := `<metadata xmlns="http://linux.duke.edu/metadata/common" packages="1"><package type="rpm"><arch>x86_64</arch><checksum type="sha256">` + digest + `</checksum><size package="7"/><location href="x86_64/example.rpm"/></package></metadata>`
	formats := []struct {
		name     string
		valid    string
		filename string
		parse    func(*testing.T, []byte) (map[string]Package, error)
	}{
		{
			name:     "deb",
			valid:    validDEB,
			filename: "amd64/example.deb",
			parse: func(_ *testing.T, data []byte) (map[string]Package, error) {
				return debPackages(data)
			},
		},
		{
			name:     "rpm",
			valid:    validRPM,
			filename: "x86_64/example.rpm",
			parse: func(t *testing.T, data []byte) (map[string]Package, error) {
				return parseRPMPackagesFromPrimaryXMLGzip(compressed(t, string(data)))
			},
		},
	}
	for _, format := range formats {
		t.Run(format.name, func(t *testing.T) {
			packages, err := format.parse(t, []byte(format.valid))
			require.NoError(t, err)
			require.Len(t, packages, 1)
			failures := []struct {
				name string
				body string
			}{
				{
					name: "path traversal",
					body: strings.ReplaceAll(format.valid, format.filename, "../"+format.filename),
				},
				{
					name: "external URL",
					body: strings.ReplaceAll(format.valid, format.filename, "https://other.example/"+format.filename),
				},
				{
					name: "invalid checksum",
					body: strings.ReplaceAll(format.valid, digest, "bad-digest"),
				},
				{
					name: "negative size",
					body: strings.ReplaceAll(format.valid, "7", "-1"),
				},
			}
			for _, failure := range failures {
				t.Run(failure.name, func(t *testing.T) {
					_, err := format.parse(t, []byte(failure.body))
					require.Error(t, err)
				})
			}
		})
	}
	t.Run("duplicate DEB entry", func(t *testing.T) {
		_, err := debPackages([]byte(validDEB + validDEB))
		require.ErrorContains(t, err, "duplicate")
	})
	rpmFailures := []struct {
		name string
		body string
	}{
		{
			name: "incorrect package count",
			body: strings.ReplaceAll(validRPM, `packages="1"`, `packages="2"`),
		},
		{
			name: "source package",
			body: strings.ReplaceAll(validRPM, "x86_64</arch>", "src</arch>"),
		},
		{
			name: "unsupported checksum",
			body: strings.ReplaceAll(validRPM, `type="sha256"`, `type="sha1"`),
		},
		{
			name: "external base",
			body: strings.ReplaceAll(validRPM, `<location `, `<location xml:base="https://other.example/" `),
		},
		{
			name: "wrong root",
			body: "<wrong/>",
		},
	}
	for _, failure := range rpmFailures {
		t.Run("rpm/"+failure.name, func(t *testing.T) {
			_, err := parseRPMPackagesFromPrimaryXMLGzip(compressed(t, failure.body))
			require.Error(t, err)
		})
	}
}
