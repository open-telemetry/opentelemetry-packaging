# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# pylint: disable=protected-access

import math
import unittest
from itertools import chain, repeat
from math import inf
from unittest.mock import patch
from urllib.error import URLError

from opentelemetry.exporter.otlp.proto.http import Compression
from opentelemetry.exporter.otlp.proto.http._log_exporter import (
    DEFAULT_ENDPOINT,
    DEFAULT_LOGS_EXPORT_PATH,
    DEFAULT_TIMEOUT,
    OTLPLogExporter,
    _append_logs_path,
)
from opentelemetry.sdk._logs.export import LogRecordExportResult

from .._timeout_cases import assert_timeout_resolution

_UNIFORM = "opentelemetry.exporter.otlp.proto.http._log_exporter.uniform"
_POST = "opentelemetry.exporter.otlp.proto.http._log_exporter._post"
_MONOTONIC = "opentelemetry.exporter.otlp.proto.http._log_exporter.monotonic"
_ENCODE = "opentelemetry.exporter.otlp.proto.http._log_exporter.encode_logs"
_URLOPEN = "opentelemetry.exporter.otlp.proto.http._common.urlopen"
_MONOTONIC = "opentelemetry.exporter.otlp.proto.http._log_exporter.monotonic"


def _ok():
    return (200, "OK")


def _503():
    return (503, "Service Unavailable")


def _404():
    return (404, "Not Found")


class TestOTLPLogExporter(unittest.TestCase):

    # ── constructor ───────────────────────────────────────────────────────────

    def test_constructor_defaults(self):
        exporter = OTLPLogExporter()
        self.assertEqual(
            exporter._endpoint,
            DEFAULT_ENDPOINT + DEFAULT_LOGS_EXPORT_PATH,
        )
        self.assertEqual(exporter._timeout, DEFAULT_TIMEOUT)
        self.assertEqual(exporter._compression, Compression.NoCompression)
        self.assertEqual(
            exporter._request_headers["Content-Type"], "application/x-protobuf"
        )
        self.assertFalse(exporter._shutdown)
        exporter.shutdown()

    def test_generic_endpoint_env_var(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._endpoint, "http://collector:4318/v1/logs")
        exporter.shutdown()

    def test_logs_endpoint_overrides_generic(self):
        with patch.dict("os.environ", {
            "OTEL_EXPORTER_OTLP_ENDPOINT": "http://generic:4318",
            "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://logs:4318/v1/logs",
        }):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._endpoint, "http://logs:4318/v1/logs")
        exporter.shutdown()

    def test_constructor_arg_overrides_env(self):
        with patch.dict("os.environ", {
            "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://env:4318/v1/logs",
        }):
            exporter = OTLPLogExporter(endpoint="http://arg:4318/v1/logs")
        self.assertEqual(exporter._endpoint, "http://arg:4318/v1/logs")
        exporter.shutdown()

    def test_timeout_generic_env_var(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_TIMEOUT": "20"}):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._timeout, 20.0)
        exporter.shutdown()

    def test_timeout_logs_env_var_overrides_generic(self):
        with patch.dict("os.environ", {
            "OTEL_EXPORTER_OTLP_TIMEOUT": "20",
            "OTEL_EXPORTER_OTLP_LOGS_TIMEOUT": "5",
        }):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._timeout, 5.0)
        exporter.shutdown()

    def test_infinite_timeout_is_kept(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_LOGS_TIMEOUT": "inf"}):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._timeout, math.inf)
        exporter.shutdown()

    def test_largest_supported_timeout_is_kept(self):
        exporter = OTLPLogExporter(timeout=2147483)
        self.assertEqual(exporter._timeout, 2147483)
        exporter.shutdown()

    def test_timeout_above_socket_limit_means_no_timeout(self):
        for timeout in (2147484, 1e10, 10**400):
            with self.subTest(timeout=timeout):
                with self.assertLogs(level="WARNING") as cm:
                    exporter = OTLPLogExporter(timeout=timeout)
                self.assertEqual(exporter._timeout, math.inf)
                self.assertIn("treating it as no timeout", cm.output[0])
                exporter.shutdown()

    def test_nan_timeout_uses_default(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_LOGS_TIMEOUT": "nan"}):
            with self.assertLogs(level="WARNING") as cm:
                exporter = OTLPLogExporter()
        self.assertEqual(exporter._timeout, DEFAULT_TIMEOUT)
        self.assertIn("Ignoring OTEL_EXPORTER_OTLP_", cm.output[0])
        exporter.shutdown()

    def test_timeout_arg_overrides_env(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_LOGS_TIMEOUT": "99"}):
            exporter = OTLPLogExporter(timeout=3)
        self.assertEqual(exporter._timeout, 3)
        exporter.shutdown()

    def test_timeout_resolution(self):
        assert_timeout_resolution(
            self, OTLPLogExporter, "OTEL_EXPORTER_OTLP_LOGS_TIMEOUT"
        )

    def test_compression_env_var_gzip(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_COMPRESSION": "gzip"}):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._compression, Compression.Gzip)
        self.assertEqual(exporter._request_headers.get("Content-Encoding"), "gzip")
        exporter.shutdown()

    def test_compression_env_var_deflate(self):
        with patch.dict("os.environ", {"OTEL_EXPORTER_OTLP_COMPRESSION": "deflate"}):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._compression, Compression.Deflate)
        self.assertEqual(exporter._request_headers.get("Content-Encoding"), "deflate")
        exporter.shutdown()

    def test_compression_logs_env_overrides_generic(self):
        with patch.dict("os.environ", {
            "OTEL_EXPORTER_OTLP_COMPRESSION": "gzip",
            "OTEL_EXPORTER_OTLP_LOGS_COMPRESSION": "deflate",
        }):
            exporter = OTLPLogExporter()
        self.assertEqual(exporter._compression, Compression.Deflate)
        exporter.shutdown()

    def test_compression_arg_gzip(self):
        exporter = OTLPLogExporter(compression=Compression.Gzip)
        self.assertEqual(exporter._compression, Compression.Gzip)
        self.assertEqual(exporter._request_headers.get("Content-Encoding"), "gzip")
        exporter.shutdown()

    def test_no_compression_header_for_none_compression(self):
        exporter = OTLPLogExporter(compression=Compression.NoCompression)
        self.assertNotIn("Content-Encoding", exporter._request_headers)
        exporter.shutdown()

    # ── export ────────────────────────────────────────────────────────────────

    def test_export_success(self):
        exporter = OTLPLogExporter()
        with patch.object(exporter, "_export", return_value=_ok()):
            result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.SUCCESS)
        exporter.shutdown()

    def test_max_request_size_defaults_to_64_mib(self):
        exporter = OTLPLogExporter()
        self.assertEqual(exporter._max_request_size, 64 * 1024 * 1024)
        exporter.shutdown()

    def test_max_request_size_arg(self):
        exporter = OTLPLogExporter(max_request_size=1024)
        self.assertEqual(exporter._max_request_size, 1024)
        exporter.shutdown()

    def test_export_drops_request_over_max_request_size(self):
        exporter = OTLPLogExporter(max_request_size=4)
        with patch(_ENCODE) as encode, patch.object(exporter, "_export") as export:
            encode.return_value.SerializeToString.return_value = b"12345"
            result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        export.assert_not_called()
        exporter.shutdown()

    def test_export_sends_request_at_max_request_size(self):
        exporter = OTLPLogExporter(max_request_size=5)
        with patch(_ENCODE) as encode, patch.object(exporter, "_export", return_value=_ok()):
            encode.return_value.SerializeToString.return_value = b"12345"
            result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.SUCCESS)
        exporter.shutdown()

    def test_non_positive_max_request_size_disables_limit(self):
        exporter = OTLPLogExporter(max_request_size=0)
        with patch(_ENCODE) as encode, patch.object(exporter, "_export", return_value=_ok()):
            encode.return_value.SerializeToString.return_value = b"12345"
            result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.SUCCESS)
        exporter.shutdown()

    def test_export_after_shutdown_returns_failure(self):
        exporter = OTLPLogExporter()
        exporter.shutdown()
        result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)

    def test_export_non_retryable_failure(self):
        exporter = OTLPLogExporter()
        with patch.object(exporter, "_export", return_value=_404()):
            result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        exporter.shutdown()

    def test_export_retry_then_deadline_exceeded(self):
        exporter = OTLPLogExporter(timeout=0.01)
        with patch.object(exporter, "_export", return_value=_503()):
            with patch(_UNIFORM, return_value=100.0):
                result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        exporter.shutdown()

    def test_export_max_retries_exhausted(self):
        exporter = OTLPLogExporter(timeout=100)
        with patch.object(exporter, "_export", return_value=_503()):
            with patch(_UNIFORM, return_value=0.0001):
                with patch.object(exporter._shutdown_is_occuring, "wait", return_value=False):
                    result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        exporter.shutdown()

    def test_shutdown_interrupts_retry(self):
        exporter = OTLPLogExporter(timeout=100)
        with patch.object(exporter, "_export", return_value=_503()):
            with patch(_UNIFORM, return_value=0.0001):
                with patch.object(exporter._shutdown_is_occuring, "wait", return_value=True):
                    result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        exporter.shutdown()

    def test_connection_error_is_retryable(self):
        exporter = OTLPLogExporter(timeout=0.01)
        with patch.object(exporter, "_export", side_effect=URLError("refused")):
            with patch(_UNIFORM, return_value=100.0):
                result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        exporter.shutdown()

    # ── _export inline retry (#247) ───────────────────────────────────────────

    def test_export_retry_gets_only_remaining_time(self):
        exporter = OTLPLogExporter(timeout=10)
        with patch(_POST, side_effect=[URLError("stale"), _ok()]) as post:
            with patch(_MONOTONIC, side_effect=[100.0, 109.0]):
                self.assertEqual(exporter._export(b"data", 10.0), _ok())
        self.assertEqual(post.call_count, 2)
        self.assertEqual(post.call_args_list[0].args[3], 10.0)
        self.assertEqual(post.call_args_list[1].args[3], 1.0)
        exporter.shutdown()

    def test_export_retry_skipped_when_time_is_up(self):
        exporter = OTLPLogExporter(timeout=10)
        error = URLError("timed out")
        with patch(_POST, side_effect=[error]) as post:
            with patch(_MONOTONIC, side_effect=[100.0, 110.0]):
                with self.assertRaises(URLError) as raised:
                    exporter._export(b"data", 10.0)
        self.assertIs(raised.exception, error)
        self.assertEqual(post.call_count, 1)
        exporter.shutdown()

    def test_export_retry_with_infinite_timeout(self):
        exporter = OTLPLogExporter(timeout=inf)
        with patch(_POST, side_effect=[URLError("stale"), _ok()]) as post:
            with patch(_MONOTONIC, side_effect=[100.0, 1e9]):
                self.assertEqual(exporter._export(b"data", inf), _ok())
        self.assertEqual(post.call_args_list[0].args[3], inf)
        self.assertEqual(post.call_args_list[1].args[3], inf)
        exporter.shutdown()

    def test_export_retry_defaults_to_exporter_timeout(self):
        exporter = OTLPLogExporter(timeout=10)
        with patch(_POST, side_effect=[URLError("stale"), _ok()]) as post:
            with patch(_MONOTONIC, side_effect=[100.0, 104.0]):
                self.assertEqual(exporter._export(b"data"), _ok())
        self.assertEqual(post.call_args_list[0].args[3], 10)
        self.assertEqual(post.call_args_list[1].args[3], 6.0)
    def test_expired_deadline_fails_export_without_raising(self):
        # The deadline has passed by the first attempt (a late wake-up, say):
        # the non-positive timeout must not reach urlopen, which raises
        # ValueError for it; the export ends as a timeout instead.
        exporter = OTLPLogExporter(timeout=1)
        clock = chain([0.0], repeat(100.0))
        with patch(_MONOTONIC, side_effect=lambda: next(clock)):
            with patch(_URLOPEN) as urlopen:
                result = exporter.export([])
        self.assertEqual(result, LogRecordExportResult.FAILURE)
        urlopen.assert_not_called()
        exporter.shutdown()

    # ── shutdown ──────────────────────────────────────────────────────────────

    def test_shutdown_sets_flag(self):
        exporter = OTLPLogExporter()
        self.assertFalse(exporter._shutdown)
        exporter.shutdown()
        self.assertTrue(exporter._shutdown)

    def test_shutdown_accepts_timeout_millis(self):
        exporter = OTLPLogExporter()
        exporter.shutdown(timeout_millis=1000)
        self.assertTrue(exporter._shutdown)

    def test_shutdown_twice_logs_warning(self):
        exporter = OTLPLogExporter()
        exporter.shutdown()
        with self.assertLogs(level="WARNING") as cm:
            exporter.shutdown()
        self.assertTrue(any("already shutdown" in msg for msg in cm.output))

    def test_force_flush_returns_true(self):
        exporter = OTLPLogExporter()
        self.assertTrue(exporter.force_flush())
        exporter.shutdown()


class TestAppendLogsPath(unittest.TestCase):
    def test_with_trailing_slash(self):
        self.assertEqual(
            _append_logs_path("http://localhost:4318/"),
            "http://localhost:4318/v1/logs",
        )

    def test_without_trailing_slash(self):
        self.assertEqual(
            _append_logs_path("http://localhost:4318"),
            "http://localhost:4318/v1/logs",
        )
