// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Command build-spec/obs writes the sources of the DEB and RPM packages built on the Open Build Service.
// For each component it writes one spec, built by debbuild for the DEB repositories and by rpmbuild for the RPM ones, and a source archive holding the payload already staged for every architecture.
//
// Each component lands in its own directory, named after its package, which is
// the content of the OBS package of the same name.
//
// Each package is versioned on its own, by the upstream version it ships
// (builder.UpstreamVersion); -version overrides that for every component.
//
// Usage:
//
//	go run ./cmd/build-spec/obs -output build/obs-sources
//	go run ./cmd/build-spec/obs -component injector -output build/obs-sources
//	go run ./cmd/build-spec/obs -version 1.0.0 -output build/obs-sources
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/builder"
)

func main() {
	log.SetFlags(0)

	printArchs := flag.Bool("print-architectures", false,
		"Print the architectures the source archives are staged for, one per line, and exit")
	version := flag.String("version", "", "Package version for every component (defaults to each component's upstream version pin)")
	release := flag.String("release", "", "Packaging revision (defaults to 1)")
	outputDir := flag.String("output", "build/obs-sources", "Output directory; each component gets a subdirectory named after its package")
	var names []string
	for _, comp := range builder.AllComponents {
		names = append(names, comp.Name)
	}
	choices := strings.Join(names, ", ") + ", or all"
	component := flag.String("component", "all", "Component to write: "+choices)
	packagingDir := flag.String("packaging-dir", "", "Path to packaging/ directory (auto-detected if empty)")
	configCheckDir := flag.String("config-check-dir", filepath.Join("build", "bin"),
		"Directory holding the prebuilt otel-config-check-<arch> binaries, one per architecture")

	flag.Parse()

	// The Makefile cross-compiles otel-config-check for each of these before
	// writing the sources, so that the list lives in one place.
	if *printArchs {
		for _, arch := range builder.Architectures {
			fmt.Println(arch)
		}
		return
	}

	pkgDir := *packagingDir
	if pkgDir == "" {
		if _, err := os.Stat("packaging"); err == nil {
			pkgDir = "packaging"
		} else {
			log.Fatal("error: could not find packaging/ directory; use -packaging-dir")
		}
	}
	pkgDir, err := filepath.Abs(pkgDir)
	if err != nil {
		log.Fatalf("error: %v", err)
	}
	absCheckDir, err := filepath.Abs(*configCheckDir)
	if err != nil {
		log.Fatalf("error: %v", err)
	}
	absOutput, err := filepath.Abs(*outputDir)
	if err != nil {
		log.Fatalf("error: %v", err)
	}

	components := builder.AllComponents
	if *component != "all" {
		selected, ok := builder.ComponentByName(*component)
		if !ok {
			log.Fatalf("error: unknown component %q (expected %s)", *component, choices)
		}
		components = []builder.Component{selected}
	}

	base := builder.Config{
		Release:      *release,
		PackagingDir: pkgDir,
	}
	configCheckBinary := func(arch string) string {
		return filepath.Join(absCheckDir, "otel-config-check-"+arch)
	}

	for _, comp := range components {
		cfg := base
		cfg.Version = strings.TrimPrefix(*version, "v")
		if cfg.Version == "" {
			if cfg.Version, err = builder.UpstreamVersion(cfg, comp.Name); err != nil {
				log.Fatalf("error: %v", err)
			}
		}
		// The directory is what gets committed to OBS, so an archive left over
		// from another version must not survive in it.
		dir := filepath.Join(absOutput, comp.PackageName)
		if err := os.RemoveAll(dir); err != nil {
			log.Fatalf("error: %v", err)
		}
		sources, err := builder.WriteOBSSources(cfg, comp, configCheckBinary, dir)
		if err != nil {
			log.Fatalf("error: %v", err)
		}
		fmt.Printf("Wrote %s\nWrote %s\n", sources.Spec, sources.Archive)
	}
}
