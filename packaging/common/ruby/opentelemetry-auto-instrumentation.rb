# frozen_string_literal: true

# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# RUBYOPT applies to every Ruby process. Both the agent's minimum version
# and a matching native protobuf extension are required, even for Bundler.
return unless RUBY_ENGINE == 'ruby' && defined?(Gem) && Gem.ruby_version >= Gem::Version.new('3.3')

gems = File.join(__dir__, 'gems')
abi = RUBY_VERSION[/\A\d+\.\d+/]
return if Dir["#{gems}/google-protobuf-*/lib/google/#{abi}/protobuf_c.so"].empty?

begin
  # Ruby 4 moved logger out of the default gems. Under bundle exec it may
  # be hidden, so let the application's load path take precedence over ours.
  $LOAD_PATH.concat(Dir["#{gems}/logger-*/lib"])

  if ENV['OTEL_CONFIG_FILE'].to_s.empty?
    # Resolve require_relative from the original gem, including its version file.
    require Dir["#{gems}/opentelemetry-auto-instrumentation-*/lib/opentelemetry-auto-instrumentation.rb"].first
    return
  end

  # The upstream Bundler hook always configures the SDK from the environment.
  # In file mode only the providers created by opentelemetry-config should run.
  require 'bundler'
  $LOAD_PATH.unshift(*Dir["#{gems}/{opentelemetry-*,google-protobuf-*,googleapis-common-protos-types-*}/lib"])
  require 'opentelemetry-sdk'
  require 'opentelemetry-metrics-sdk'
  require 'opentelemetry-logs-sdk'
  require 'opentelemetry-exporter-otlp'
  require 'opentelemetry-exporter-otlp-metrics'
  require 'opentelemetry-exporter-otlp-logs'
  require 'opentelemetry-instrumentation-all'
  require 'opentelemetry-config'

  sdk = OpenTelemetry::Config.configure
  return if sdk.equal?(OpenTelemetry::Config::NOOP_SDK)

  at_exit { sdk.shutdown(timeout: 5) }

  # Instrumentations check for their target libraries after Bundler loads them.
  Bundler::Runtime.prepend(Module.new do
    def require(*groups)
      super.tap { OpenTelemetry::Instrumentation.registry.install_all }
    end
  end)
  Bundler.require if ENV['OTEL_RUBY_REQUIRE_BUNDLER'] == 'true'
rescue LoadError, StandardError => e
  warn "[OpenTelemetry] Skipping Ruby auto-instrumentation: #{e.message}"
end
