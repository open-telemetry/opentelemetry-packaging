# OpenTelemetry Ruby auto-instrumentation

The injector loads the Ruby agent through `RUBYOPT` and points `OTEL_RUBY_ADDITIONAL_GEM_PATH` at `/usr/lib/opentelemetry/ruby/glibc`.
The package supports CRuby 3.3, 3.4, and 4.0 on glibc.
Other interpreters skip instrumentation before loading Bundler or the native protobuf extension.

The agent installs instrumentations when the application calls `Bundler.require`.
For a Bundler application that does not call it, set `OTEL_RUBY_REQUIRE_BUNDLER=true` and start the application in the directory containing its Gemfile.
Alternatively, set `BUNDLE_GEMFILE` in the application's environment because the injector only accepts `OTEL_` variables in `default_env.conf` by default.
The application does not need to declare any OpenTelemetry gems.

By default, the upstream agent configures the SDK from environment variables.
To use the packaged reference configuration, set `OTEL_CONFIG_FILE=/etc/opentelemetry/ruby/otel-config.yaml` for the application.
The file uses the Ruby SDK's experimental declarative configuration support and interpolates the OTLP endpoint, headers, service name, and resource attributes.

The package installs the dependency versions and checksums in `/usr/share/doc/opentelemetry-ruby-autoinstrumentation/Gemfile.lock`.
Only the native protobuf gem for the installed architecture is included.
