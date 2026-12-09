# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

from importlib.metadata import entry_points

from opentelemetry.exporter.otlp.proto.grpc import _log_exporter, log_exporter


def test_public_and_deprecated_paths_are_the_same_module():
    assert log_exporter is _log_exporter
    assert log_exporter.OTLPLogExporter is _log_exporter.OTLPLogExporter


def test_logs_entry_point_uses_public_path():
    (entry_point,) = entry_points(group="opentelemetry_logs_exporter", name="otlp_proto_grpc")
    assert entry_point.value == "opentelemetry.exporter.otlp.proto.grpc.log_exporter:OTLPLogExporter"
    assert entry_point.load() is log_exporter.OTLPLogExporter
