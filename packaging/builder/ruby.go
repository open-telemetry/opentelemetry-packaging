// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package builder

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type rubyGemPin struct {
	name, version, platform, digest string
}

func (p rubyGemPin) fullName() string {
	return p.name + "-" + p.version + p.platform
}

// Bundler records each resolved artifact once in GEM and again in CHECKSUMS.
// Match only the four-space specs, not their more deeply indented dependencies.
var rubySpec = regexp.MustCompile(`^    ([a-zA-Z0-9_.-]+) \(([0-9]+[a-zA-Z0-9.]*)(-[a-zA-Z0-9_-]+)?\)$`)

func readRubyPins(cfg Config) ([]rubyGemPin, error) {
	data, err := os.ReadFile(filepath.Join(cfg.PackagingDir, "common", "ruby", "Gemfile.lock"))
	if err != nil {
		return nil, err
	}
	specs, checksums, ok := strings.Cut(string(data), "\nCHECKSUMS\n")
	if !ok {
		return nil, fmt.Errorf("missing Gemfile.lock checksums: run bundle lock --add-checksums")
	}
	digests := make(map[string]string)
	for line := range strings.SplitSeq(checksums, "\n") {
		if line == "" {
			break
		}
		if key, sum, ok := strings.Cut(strings.TrimSpace(line), " sha256="); ok {
			digests[key] = sum
		}
	}
	var pins []rubyGemPin
	for line := range strings.SplitSeq(specs, "\n") {
		if !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "     ") {
			continue
		}
		m := rubySpec.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("invalid gem spec %q", line)
		}
		digest := digests[strings.TrimSpace(line)]
		if len(digest) != 64 {
			return nil, fmt.Errorf("missing SHA-256 for %s", strings.TrimSpace(line))
		}
		pins = append(pins, rubyGemPin{m[1], m[2], m[3], digest})
	}
	if len(pins) == 0 {
		return nil, fmt.Errorf("no gems in Gemfile.lock")
	}
	return pins, nil
}

func rubyBundlePins(cfg Config) ([]rubyGemPin, error) {
	platform := map[string]string{"amd64": "-x86_64-linux-gnu", "arm64": "-aarch64-linux-gnu"}[cfg.Arch]
	if platform == "" {
		return nil, fmt.Errorf("unsupported Ruby architecture %q", cfg.Arch)
	}
	pins, err := readRubyPins(cfg)
	if err != nil {
		return nil, err
	}
	var selected []rubyGemPin
	native := false
	for _, pin := range pins {
		if pin.name == "google-protobuf" {
			if pin.platform != platform {
				continue
			}
			native = true
		} else if pin.platform != "" {
			return nil, fmt.Errorf("unexpected platform gem %s", pin.fullName())
		}
		selected = append(selected, pin)
	}
	if !native {
		return nil, fmt.Errorf("missing native google-protobuf for %s", cfg.Arch)
	}
	return selected, nil
}

// Fetch the locked gems directly so the build host needs neither Ruby nor
// native extensions for the target architecture.
func downloadRubyAgent(cfg Config, destDir string) error {
	pins, err := rubyBundlePins(cfg)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "otel-gems-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, pin := range pins {
		name := pin.fullName()
		path := filepath.Join(tmp, name+".gem")
		if err := downloadFile("https://rubygems.org/gems/"+name+".gem", path); err != nil {
			return err
		}
		if err := verifyFileSHA256(path, pin.digest); err != nil {
			return err
		}
		if err := extractRubyGem(path, filepath.Join(destDir, "gems", name)); err != nil {
			return fmt.Errorf("extracting %s: %w", name, err)
		}
	}
	return nil
}

// A .gem is a tar containing a compressed tar of the installed files.
func extractRubyGem(path, dest string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	outer := tar.NewReader(f)
	for {
		hdr, err := outer.Next()
		if err == io.EOF {
			return fmt.Errorf("missing data.tar.gz")
		}
		if err != nil {
			return err
		}
		if hdr.Name == "data.tar.gz" {
			break
		}
	}
	gz, err := gzip.NewReader(outer)
	if err != nil {
		return err
	}
	defer gz.Close()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !filepath.IsLocal(hdr.Name) {
			return fmt.Errorf("invalid gem path %q", hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("unsupported gem entry %q (type %d)", hdr.Name, hdr.Typeflag)
		}
		if err := root.MkdirAll(filepath.Dir(hdr.Name), 0o755); err != nil {
			return err
		}
		out, err := root.OpenFile(hdr.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, tr)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
}
