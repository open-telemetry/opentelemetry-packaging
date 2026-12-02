// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/stretchr/testify/require"
)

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
	packages := fmt.Sprintf("Package: example\nVersion: 1.0-1.1\nArchitecture: amd64\nFilename: ./amd64/example_1.0-1.1_amd64.deb\nSize: 7\nSHA256: %x\n\n", sha256.Sum256([]byte("package")))
	files := map[string][]byte{
		"Release.key": publicKey(t, key), "Packages": []byte(packages), "Packages.gz": compressed(t, packages),
	}
	files["Release"] = []byte(fmt.Sprintf("Origin: test\nSHA256:\n %x %d Packages\n %x %d Packages.gz\n", sha256.Sum256(files["Packages"]), len(files["Packages"]), sha256.Sum256(files["Packages.gz"]), len(files["Packages.gz"])))
	signRelease(t, key, files)
	return files
}

func rpmFixture(t *testing.T, key *openpgp.Entity) map[string][]byte {
	t.Helper()
	files := map[string][]byte{"repodata/repomd.xml.key": publicKey(t, key)}
	var entries strings.Builder
	for _, kind := range []string{"primary", "filelists", "other"} {
		body := "<metadata/>"
		if kind == "primary" {
			body = fmt.Sprintf(`<metadata xmlns="http://linux.duke.edu/metadata/common" packages="1"><package type="rpm"><name>example</name><arch>x86_64</arch><checksum type="sha256">%x</checksum><size package="7"/><location href="x86_64/example-1.0-1.1.x86_64.rpm"/></package></metadata>`, sha256.Sum256([]byte("package")))
		}
		data := compressed(t, body)
		digest := fmt.Sprintf("%x", sha256.Sum256(data))
		name := "repodata/" + digest + "-" + kind + ".xml.gz"
		files[name] = data
		fmt.Fprintf(&entries, `<data type="%s"><checksum type="sha256">%s</checksum><size>%d</size><location href="%s"/></data>`, kind, digest, len(data), name)
	}
	files["repodata/repomd.xml"] = []byte(`<repomd xmlns="http://linux.duke.edu/metadata/repo">` + entries.String() + `</repomd>`)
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

func TestVerifiedSnapshots(t *testing.T) {
	for _, repo := range []string{"debian", "ubuntu", "rpm"} {
		t.Run(repo, func(t *testing.T) {
			key := testKey(t)
			files := debFixture(t, key)
			if repo == "rpm" {
				files = rpmFixture(t, key)
			}
			server := serveFiles(t, repositoryFiles(repo, files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			fetch := s.FetchDEB
			name := "amd64/example_1.0-1.1_amd64.deb"
			if repo == "rpm" {
				fetch = s.FetchRPM
				name = "x86_64/example-1.0-1.1.x86_64.rpm"
			}
			snapshot, err := fetch(t.Context(), repo)
			require.NoError(t, err)
			require.Equal(t, repo, snapshot.Repository)
			require.Equal(t, files, snapshot.Metadata, "preserve every metadata file byte for byte")
			require.Equal(t, map[string]Package{name: {Path: name, Size: 7, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("package")))}}, snapshot.Packages)
		})
	}
}

func TestSnapshotVerificationFailures(t *testing.T) {
	for _, repo := range []string{"debian", "rpm"} {
		for _, failure := range []string{"wrong pin", "extra key in bundle", "extra key in same armor block", "wrong signer in key bundle", "bad signature", "bad metadata"} {
			t.Run(repo+"/"+failure, func(t *testing.T) {
				key := testKey(t)
				files := debFixture(t, key)
				keyName, entry, sig, index := "Release.key", "Release", "Release.gpg", "Packages"
				if repo == "rpm" {
					files = rpmFixture(t, key)
					keyName, entry, sig = "repodata/repomd.xml.key", "repodata/repomd.xml", "repodata/repomd.xml.asc"
					for name := range files {
						if strings.HasSuffix(name, "-filelists.xml.gz") {
							index = name
						}
					}
				}
				pin := hex.EncodeToString(key.PrimaryKey.Fingerprint)
				switch failure {
				case "wrong pin":
					pin = testFingerprint
				case "extra key in bundle":
					files[keyName] = append(files[keyName], publicKey(t, testKey(t))...)
				case "extra key in same armor block":
					var buf bytes.Buffer
					w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
					require.NoError(t, err)
					require.NoError(t, key.Serialize(w))
					require.NoError(t, testKey(t).Serialize(w))
					require.NoError(t, w.Close())
					files[keyName] = buf.Bytes()
				case "wrong signer in key bundle":
					other := testKey(t)
					files[keyName] = append(files[keyName], publicKey(t, other)...)
					files[sig] = signature(t, other, files[entry])
				case "bad signature":
					files[entry] = append(files[entry], []byte("tampered")...)
				case "bad metadata":
					files[index] = []byte("corrupt")
				}
				server := serveFiles(t, repositoryFiles(repo, files))
				s := sourceForTest(t, server.URL, server.URL)
				s.fingerprint = pin
				fetch := s.FetchDEB
				if repo == "rpm" {
					fetch = s.FetchRPM
				}
				snapshot, err := fetch(t.Context(), repo)
				require.Error(t, err)
				require.Nil(t, snapshot, "never expose partially verified metadata")
			})
		}
	}
}

func TestSnapshotRestarts(t *testing.T) {
	for _, repo := range []string{"debian", "rpm"} {
		for _, recover := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recover=%t", repo, recover), func(t *testing.T) {
				key := testKey(t)
				files := debFixture(t, key)
				entry, index := "InRelease", "Packages"
				if repo == "rpm" {
					files = rpmFixture(t, key)
					entry = "repodata/repomd.xml"
					for name := range files {
						if strings.HasSuffix(name, "-primary.xml.gz") {
							index = name
						}
					}
				}
				starts := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					name := strings.TrimPrefix(r.URL.Path, "/"+repo+"/")
					if name == entry {
						starts++
					}
					if name == index && (!recover || starts == 1) {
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
				fetch := s.FetchDEB
				if repo == "rpm" {
					fetch = s.FetchRPM
				}
				snapshot, err := fetch(t.Context(), repo)
				if recover {
					require.NoError(t, err)
					require.NotNil(t, snapshot)
				} else {
					require.ErrorIs(t, err, errInconsistent)
					require.Nil(t, snapshot)
				}
				require.Equal(t, 2, starts, "restart the whole repository, bounded by Retries")
			})
		}
	}
}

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

func TestRPMMetadataValidation(t *testing.T) {
	for _, failure := range []string{"no primary", "multiple primary", "path traversal", "external base", "wrong checksum type", "missing size", "wrong root"} {
		t.Run(failure, func(t *testing.T) {
			key := testKey(t)
			files := rpmFixture(t, key)
			index := string(files["repodata/repomd.xml"])
			switch failure {
			case "no primary":
				index = strings.ReplaceAll(index, `type="primary"`, `type="other"`)
			case "multiple primary":
				index = strings.ReplaceAll(index, `type="filelists"`, `type="primary"`)
			case "path traversal":
				index = strings.ReplaceAll(index, `href="repodata/`, `href="../repodata/`)
			case "external base":
				index = strings.ReplaceAll(index, `<location `, `<location xml:base="https://other.example/" `)
			case "wrong checksum type":
				index = strings.ReplaceAll(index, `type="sha256"`, `type="sha1"`)
			case "missing size":
				index = strings.ReplaceAll(strings.ReplaceAll(index, "<size>", "<other-size>"), "</size>", "</other-size>")
			case "wrong root":
				index = "<wrong/>"
			}
			files["repodata/repomd.xml"] = []byte(index)
			files["repodata/repomd.xml.asc"] = signature(t, key, []byte(index))
			server := serveFiles(t, repositoryFiles("rpm", files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			snapshot, err := s.FetchRPM(t.Context(), "rpm")
			require.Error(t, err)
			require.Nil(t, snapshot)
		})
	}
}

func TestDEBSignedMetadataConsistency(t *testing.T) {
	for _, failure := range []string{"different Release", "bad InRelease", "missing checksum", "invalid checksum", "bad gzip", "different gzip"} {
		t.Run(failure, func(t *testing.T) {
			key := testKey(t)
			files := debFixture(t, key)
			switch failure {
			case "different Release":
				files["Release"] = append([]byte("Label: another release\n"), files["Release"]...)
				files["Release.gpg"] = signature(t, key, files["Release"])
			case "bad InRelease":
				files["InRelease"] = bytes.Replace(files["InRelease"], []byte("Origin: test"), []byte("Origin: fake"), 1)
			case "missing checksum":
				files["Release"] = bytes.ReplaceAll(files["Release"], []byte("Packages.gz"), []byte("Other.gz"))
				signRelease(t, key, files)
			case "invalid checksum":
				files["Release"] = []byte("SHA256:\n invalid 1 Packages\n")
				signRelease(t, key, files)
			case "bad gzip", "different gzip":
				data := []byte("not gzip")
				if failure == "different gzip" {
					data = compressed(t, "different index")
				}
				files["Release"] = bytes.ReplaceAll(files["Release"], []byte(fmt.Sprintf("%x %d Packages.gz", sha256.Sum256(files["Packages.gz"]), len(files["Packages.gz"]))), []byte(fmt.Sprintf("%x %d Packages.gz", sha256.Sum256(data), len(data))))
				files["Packages.gz"] = data
				signRelease(t, key, files)
			}
			server := serveFiles(t, repositoryFiles("debian", files))
			s := sourceForTest(t, server.URL, server.URL)
			s.fingerprint = hex.EncodeToString(key.PrimaryKey.Fingerprint)
			snapshot, err := s.FetchDEB(t.Context(), "debian")
			require.Error(t, err)
			require.Nil(t, snapshot)
		})
	}
}

func TestPackageIndexValidation(t *testing.T) {
	digest := strings.Repeat("a", 64)
	validDEB := "Filename: amd64/example.deb\nSize: 7\nSHA256: " + digest + "\n\n"
	validRPM := `<metadata xmlns="http://linux.duke.edu/metadata/common" packages="1"><package type="rpm"><arch>x86_64</arch><checksum type="sha256">` + digest + `</checksum><size package="7"/><location href="x86_64/example.rpm"/></package></metadata>`
	for _, format := range []string{"deb", "rpm"} {
		t.Run(format, func(t *testing.T) {
			valid := validDEB
			parse := debPackages
			filename := "amd64/example.deb"
			if format == "rpm" {
				valid, filename = validRPM, "x86_64/example.rpm"
				parse = func(data []byte) (map[string]Package, error) { return rpmPackages(compressed(t, string(data))) }
			}
			packages, err := parse([]byte(valid))
			require.NoError(t, err)
			require.Len(t, packages, 1)
			for _, bad := range []string{
				strings.ReplaceAll(valid, filename, "../"+filename),
				strings.ReplaceAll(valid, filename, "https://other.example/"+filename),
				strings.ReplaceAll(valid, digest, "bad-digest"),
				strings.ReplaceAll(valid, "7", "-1"),
			} {
				_, err := parse([]byte(bad))
				require.Error(t, err, bad)
			}
		})
	}
	_, err := debPackages([]byte(validDEB + validDEB))
	require.ErrorContains(t, err, "duplicate")
	for _, bad := range []string{
		strings.ReplaceAll(validRPM, `packages="1"`, `packages="2"`),
		strings.ReplaceAll(validRPM, "x86_64</arch>", "src</arch>"),
		strings.ReplaceAll(validRPM, `type="sha256"`, `type="sha1"`),
		strings.ReplaceAll(validRPM, `<location `, `<location xml:base="https://other.example/" `),
		"<wrong/>",
	} {
		_, err := rpmPackages(compressed(t, bad))
		require.Error(t, err, bad)
	}
}
