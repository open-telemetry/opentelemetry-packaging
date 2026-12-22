// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// mkvendor writes the sources of the mock acme-java-autoinstrumentation package used by the
// vendor-replacement integration tests. The package provides the same virtual
// name as the upstream Java auto-instrumentation package and conflicts with
// and replaces its concrete name, mirroring the vendor package recipe in
// docs/design/packages-meta-architecture.md. It ships a dummy agent file and
// its own conf.d drop-in so the tests can tell vendor and upstream files
// apart.
//
// The sources are written with packaging/builder, exactly as a real vendor
// would: the component declares its relations and brands itself through
// builder.Config, and builder.WriteOBSSources writes the spec and the staged
// source archive, which the Makefile then builds with debbuild and rpmbuild
// like the upstream packages. That keeps this mock honest — it exercises the
// same API surface a vendor depends on, so a change that breaks vendor
// packages breaks these tests too.
//
// This is a test-only tool; the mock vendor component deliberately does not
// live in packaging/builder, where it would show up in the production
// component list used by cmd/build-spec/obs.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/builder"
)

// AgentContent is the payload of the dummy vendor agent JAR. The vendor tests
// assert on the "ACME" substring to tell the vendor agent from the upstream
// one.
const AgentContent = "ACME vendor test agent\n"

// dropInContent is the vendor's conf.d drop-in. It uses the same key as the
// upstream packaging/common/java/injector.conf, pointing at the same path the
// vendor package installs its own agent to.
const dropInContent = `# ACME vendor drop-in
# Installed by acme-java-autoinstrumentation package

jvm_auto_instrumentation_agent_path=/usr/lib/opentelemetry/java/opentelemetry-javaagent.jar
`

const description = "Mock ACME vendor replacement for the OpenTelemetry Java auto-instrumentation (test only)"

// vendorComponent is the mock vendor package. Provides carries the virtual
// name it satisfies, while Conflicts and Replaces name the concrete upstream
// package it displaces; the spec renders Replaces as DEB Replaces and RPM
// Obsoletes.
var vendorComponent = builder.Component{
	Name:        "acme-java",
	PackageName: "acme-java-autoinstrumentation",
	Description: description,
	Noarch:      true,
	Relations: builder.Relations{
		Provides:  []string{"opentelemetry-java-autoinstrumentation1"},
		Conflicts: []string{"opentelemetry-java-autoinstrumentation"},
		Replaces:  []string{"opentelemetry-java-autoinstrumentation"},
		Suggests:  []string{"opentelemetry-injector1"},
	},
	ContentsFunc: vendorContents,
}

// vendorContents stages the two files the package ships.
func vendorContents(builder.Config) (builder.Contents, func(), error) {
	staging, err := os.MkdirTemp("", "acme-java-*")
	if err != nil {
		return nil, nil, fmt.Errorf("creating staging directory: %w", err)
	}
	cleanup := func() { os.RemoveAll(staging) }

	agentPath := filepath.Join(staging, "opentelemetry-javaagent.jar")
	if err := os.WriteFile(agentPath, []byte(AgentContent), 0o644); err != nil {
		return nil, cleanup, fmt.Errorf("writing dummy agent: %w", err)
	}
	dropInPath := filepath.Join(staging, "java.conf")
	if err := os.WriteFile(dropInPath, []byte(dropInContent), 0o644); err != nil {
		return nil, cleanup, fmt.Errorf("writing drop-in: %w", err)
	}

	return builder.Contents{
		builder.RegularFile(agentPath, "/usr/lib/opentelemetry/java/opentelemetry-javaagent.jar", 0o644),
		builder.RegularFile(dropInPath, "/etc/opentelemetry/injector/conf.d/java.conf", 0o644),
	}, cleanup, nil
}

func main() {
	version := flag.String("version", "1.0.0", "package version")
	output := flag.String("output", "build/obs-sources-vendor", "output directory; the sources go into a subdirectory named after the package")
	flag.Parse()

	// The mock ships no lifecycle scripts and stages its payload from a temp
	// directory, so it needs no PackagingDir: a vendor writing its own
	// component brings its own layout.
	cfg := builder.Config{
		Version:    *version,
		Maintainer: "The ACME Company",
		License:    "Apache-2.0",
		Homepage:   "https://github.com/open-telemetry/opentelemetry-packaging",
	}

	dir := filepath.Join(*output, vendorComponent.PackageName)
	if err := os.RemoveAll(dir); err != nil {
		log.Fatalf("error: %v", err)
	}
	// The component is architecture-independent and bundles no
	// otel-config-check binary, so no binary path is ever asked for.
	noConfigCheck := func(string) string { return "" }
	sources, err := builder.WriteOBSSources(cfg, vendorComponent, noConfigCheck, dir)
	if err != nil {
		log.Fatalf("error: %v", err)
	}
	fmt.Printf("Wrote %s\nWrote %s\n", sources.Spec, sources.Archive)
}
