// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ruby_test

import (
	"testing"
	"time"

	"github.com/open-telemetry/opentelemetry-packaging/testutil"
	"github.com/open-telemetry/opentelemetry-packaging/testutil/otelsink"
	"github.com/stretchr/testify/assert"
	"github.com/testcontainers/testcontainers-go"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func TestRubyAutoInstrumentation(t *testing.T) {
	t.Run("deb/ruby-3.3", func(t *testing.T) {
		runRubyCase(t, "deb", "ruby:3.3-slim-bookworm", false)
	})
	t.Run("deb/ruby-4.0", func(t *testing.T) {
		runRubyCase(t, "deb", "ruby:4.0", false)
	})
	t.Run("rpm/fedora-43", func(t *testing.T) {
		runRubyCase(t, "rpm", "fedora:43", false)
	})
}

func TestRubyDeclarativeConfiguration(t *testing.T) {
	t.Run("deb/ruby-3.3", func(t *testing.T) {
		runRubyCase(t, "deb", "ruby:3.3-slim-bookworm", true)
	})
	t.Run("deb/ruby-4.0", func(t *testing.T) {
		runRubyCase(t, "deb", "ruby:4.0", true)
	})
}

func TestRubyUnsupportedInterpreter(t *testing.T) {
	t.Run("deb/debian-12", func(t *testing.T) {
		container := startRuby(t, "deb", "debian:12-slim", nil, nil)
		// Verify injection actually happened, so a missing drop-in cannot pass.
		testutil.ExecSucceeds(t, t.Context(), container, "ruby", "-e", `
    abort RUBY_VERSION unless RUBY_VERSION.start_with?("3.1.")
    abort "missing injector" unless ENV.fetch("RUBYOPT").include?("opentelemetry-auto-instrumentation.rb")
    abort "agent loaded on unsupported Ruby" if defined?(OpenTelemetry) || defined?(Bundler)
  `)
	})
}

func startRuby(t *testing.T, format, image string, env map[string]string, ports []int) testcontainers.Container {
	t.Helper()
	return testutil.StartServiceContainerOpts(t, t.Context(), testutil.ServiceContainerOptions{
		DockerfilePath:  "packaging/tests/ruby/Dockerfile." + format,
		BuildArgs:       map[string]*string{"BASE_IMAGE": &image},
		ExposedPorts:    []string{"3000/tcp"},
		WaitPort:        "3000/tcp",
		WaitPath:        "/",
		Env:             env,
		HostAccessPorts: ports,
	})
}

func runRubyCase(t *testing.T, format, image string, declarative bool) {
	t.Helper()
	sink := otelsink.Start(t)
	env := sink.Env()
	// The injector's default sampling rate can drop every request in a short test.
	env["OTEL_TRACES_SAMPLER"] = "always_on"
	env["OTEL_TRACES_EXPORTER"] = "otlp"
	if declarative {
		// If the file is ignored, the environment alone cannot export any traces.
		env["OTEL_TRACES_EXPORTER"] = "none"
		env["OTEL_CONFIG_FILE"] = "/etc/opentelemetry/ruby/otel-config.yaml"
	}
	container := startRuby(t, format, image, env, sink.HostAccessPorts())
	defer func() {
		if t.Failed() {
			t.Log(testutil.ContainerLogs(t, t.Context(), container))
		}
	}()
	assert.Equal(t, 200, testutil.ContainerHTTPGet(t, t.Context(), container, "3000/tcp", "/"))
	traces := sink.WaitForTraces(t, 90*time.Second, func(tr *otelsink.Traces) bool {
		return tr.WithKind(tracepb.Span_SPAN_KIND_CLIENT).WithResourceAttribute("service.name", "ruby-testapp").Len() > 0
	})
	spans := traces.WithKind(tracepb.Span_SPAN_KIND_CLIENT).WithResourceAttribute("service.name", "ruby-testapp").Spans()
	assert.Equal(t, "OpenTelemetry::Instrumentation::Net::HTTP", spans[0].Scope.GetName())
}
