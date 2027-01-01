// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRubyBundlePins(t *testing.T) {
	cfg := Config{PackagingDir: ".."}
	version, err := UpstreamVersion(cfg, "ruby")
	require.NoError(t, err)
	for arch, platform := range map[string]string{"amd64": "-x86_64-linux-gnu", "arm64": "-aarch64-linux-gnu"} {
		t.Run(arch, func(t *testing.T) {
			cfg.Arch = arch
			pins, err := rubyBundlePins(cfg)
			require.NoError(t, err)
			gems := map[string]rubyGemPin{}
			for _, pin := range pins {
				assert.NotContains(t, gems, pin.name)
				gems[pin.name] = pin
				digest, err := hex.DecodeString(pin.digest)
				require.NoError(t, err)
				assert.Len(t, digest, sha256.Size)
			}
			assert.Equal(t, platform, gems["google-protobuf"].platform)
			assert.Equal(t, version, gems["opentelemetry-auto-instrumentation"].version)
			assert.Contains(t, gems, "opentelemetry-config")
		})
	}
}

func TestRubyRejectsIncompleteLock(t *testing.T) {
	cfg := Config{PackagingDir: t.TempDir(), Arch: "amd64"}
	dir := filepath.Join(cfg.PackagingDir, "common", "ruby")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	lock := filepath.Join(dir, "Gemfile.lock")
	spec := "google-protobuf (4.37.1-aarch64-linux-gnu)"
	data := "GEM\n  specs:\n    " + spec + "\n      rake (~> 13.3)\n\nCHECKSUMS\n"
	require.NoError(t, os.WriteFile(lock, []byte(data), 0o644))
	_, err := rubyBundlePins(cfg)
	require.ErrorContains(t, err, "missing SHA-256")
	data += "  " + spec + " sha256=" + strings.Repeat("a", 64) + "\n"
	require.NoError(t, os.WriteFile(lock, []byte(data), 0o644))
	_, err = rubyBundlePins(cfg)
	require.ErrorContains(t, err, "missing native google-protobuf for amd64")
}

func writeTestGem(t *testing.T, files map[string]string) string {
	t.Helper()

	var payload bytes.Buffer
	gz := gzip.NewWriter(&payload)
	inner := tar.NewWriter(gz)
	for name, body := range files {
		require.NoError(t, inner.WriteHeader(&tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}))
		_, err := inner.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, inner.Close())
	require.NoError(t, gz.Close())

	path := filepath.Join(t.TempDir(), "fixture.gem")
	f, err := os.Create(path)
	require.NoError(t, err)

	outer := tar.NewWriter(f)
	require.NoError(t, outer.WriteHeader(&tar.Header{
		Name: "data.tar.gz",
		Mode: 0o644,
		Size: int64(payload.Len()),
	}))
	_, err = outer.Write(payload.Bytes())
	require.NoError(t, err)
	require.NoError(t, outer.Close())
	require.NoError(t, f.Close())

	return path
}

func TestExtractRubyGem(t *testing.T) {
	gem := writeTestGem(t, map[string]string{
		"lib/opentelemetry-auto-instrumentation.rb": "puts :ok\n",
	})
	dest := t.TempDir()

	require.NoError(t, extractRubyGem(gem, dest))

	data, err := os.ReadFile(filepath.Join(dest, "lib", "opentelemetry-auto-instrumentation.rb"))
	require.NoError(t, err)
	assert.Equal(t, "puts :ok\n", string(data))
}

func TestExtractRubyGemRejectsTraversal(t *testing.T) {
	gem := writeTestGem(t, map[string]string{"../escape": "nope"})

	err := extractRubyGem(gem, t.TempDir())
	require.ErrorContains(t, err, "invalid gem path")
}
