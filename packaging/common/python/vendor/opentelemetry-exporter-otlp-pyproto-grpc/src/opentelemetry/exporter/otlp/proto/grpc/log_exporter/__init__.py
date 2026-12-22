# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# Public module path since opentelemetry-exporter-otlp-proto-grpc 1.46.0, which
# the declarative configurator (opentelemetry-configuration) imports; the
# _log_exporter path remains as the deprecated alias.
import sys as _sys
import opentelemetry.exporter.otlp._proto.grpc._log_exporter as _mod

_sys.modules[__name__] = _mod
