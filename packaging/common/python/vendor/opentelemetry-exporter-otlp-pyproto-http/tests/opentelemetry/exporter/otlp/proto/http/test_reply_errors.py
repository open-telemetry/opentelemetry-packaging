# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# pylint: disable=protected-access

"""Errors raised while reading the collector's reply.

``urlopen`` wraps only the errors raised while sending the request in
``URLError``. These tests run each exporter against local servers that fail
after the request was sent, and check that ``export()`` handles the failure
like any other connection error: it retries, returns FAILURE instead of
raising, and reports the error to the exporter's internal metrics.
"""

import os
import socket
import ssl
import struct
import time
from contextlib import contextmanager
from http.client import HTTPException
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Event, Lock, Thread
from types import SimpleNamespace
from unittest.mock import patch
from urllib.error import URLError

import pytest

from opentelemetry.exporter.otlp.proto.http._common import _post
from opentelemetry.exporter.otlp.proto.http._log_exporter import (
    OTLPLogExporter,
)
from opentelemetry.exporter.otlp.proto.http.metric_exporter import (
    OTLPMetricExporter,
)
from opentelemetry.exporter.otlp.proto.http.trace_exporter import (
    _MAX_RETRYS,
    OTLPSpanExporter,
)
from opentelemetry.sdk._logs.export import LogRecordExportResult
from opentelemetry.sdk.metrics.export import MetricExportResult, MetricsData
from opentelemetry.sdk.trace.export import SpanExportResult

_HTTP = "opentelemetry.exporter.otlp.proto.http"

# (exporter class, module that imports `uniform`, empty batch, FAILURE value)
_EXPORTERS = [
    pytest.param(
        OTLPSpanExporter,
        _HTTP + ".trace_exporter",
        [],
        SpanExportResult.FAILURE,
        id="spans",
    ),
    pytest.param(
        OTLPLogExporter,
        _HTTP + "._log_exporter",
        [],
        LogRecordExportResult.FAILURE,
        id="logs",
    ),
    pytest.param(
        OTLPMetricExporter,
        _HTTP + ".metric_exporter",
        MetricsData(resource_metrics=[]),
        MetricExportResult.FAILURE,
        id="metrics",
    ),
]

# The time a slow server holds a request before replying; far longer than the
# client timeouts below. Teardown releases the handlers early.
_SLOW_REPLY_SEC = 10
_CLIENT_TIMEOUT_SEC = 0.3


@pytest.fixture(autouse=True)
def _no_proxy(monkeypatch):
    """Keep proxies from the environment or the OS away from the local server.

    A non-empty ``no_proxy`` also stops urllib from falling back to the macOS
    and Windows system proxy settings.
    """
    for name in list(os.environ):
        if name.lower().endswith("_proxy"):
            monkeypatch.delenv(name)
    monkeypatch.setenv("no_proxy", "*")
    monkeypatch.setenv("NO_PROXY", "*")


class _Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        self.server.count_request()
        self.server.misbehave(self)

    def log_message(self, *args):
        pass


class _Server(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, misbehave):
        super().__init__(("127.0.0.1", 0), _Handler)
        self.misbehave = misbehave
        self.release = Event()
        self.requests = 0
        self._lock = Lock()

    def count_request(self):
        with self._lock:
            self.requests += 1

    @property
    def url(self):
        return "http://127.0.0.1:{}/v1/data".format(self.server_address[1])


def _reply_late(handler):
    handler.server.release.wait(_SLOW_REPLY_SEC)
    try:
        handler.send_response(200)
        handler.end_headers()
    except OSError:
        pass  # The client gave up and closed the connection.


def _drop_connection(handler):
    # Close without sending anything: the client reads EOF where the status
    # line should be and raises http.client.RemoteDisconnected.
    handler.close_connection = True


def _reset_connection(handler):
    # Close with SO_LINGER 0, which sends a TCP RST: the client raises
    # ConnectionResetError.
    handler.connection.setsockopt(
        socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0)
    )
    handler.close_connection = True


def _reply_unavailable(handler):
    handler.send_response(503)
    handler.end_headers()


def _reply_garbage(handler):
    # A malformed status line: the client raises http.client.BadStatusLine,
    # an HTTPException that is not an OSError.
    handler.wfile.write(b"garbage\r\n\r\n")
    handler.close_connection = True


@contextmanager
def _serve(misbehave):
    server = _Server(misbehave)
    thread = Thread(
        target=server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
    )
    thread.start()
    try:
        yield server
    finally:
        server.release.set()
        server.shutdown()
        server.server_close()


@contextmanager
def _recorded_export_operation(exporter):
    """Capture the result object the exporter fills for its internal metrics."""
    recorded = SimpleNamespace(error=None, error_attrs=None)

    @contextmanager
    def export_operation(*args, **kwargs):
        yield recorded

    with patch.object(exporter._metrics, "export_operation", export_operation):
        yield recorded


# ── _post ─────────────────────────────────────────────────────────────────────


@pytest.mark.parametrize(
    "misbehave, reason_type",
    [
        pytest.param(_reply_late, TimeoutError, id="read-timeout"),
        pytest.param(_drop_connection, ConnectionResetError, id="dropped"),
        pytest.param(_reset_connection, ConnectionResetError, id="reset"),
    ],
)
def test_post_wraps_reply_errors_in_url_error(misbehave, reason_type):
    with _serve(misbehave) as server:
        with pytest.raises(URLError) as caught:
            _post(
                server.url,
                b"data",
                {},
                _CLIENT_TIMEOUT_SEC,
                ssl.create_default_context(),
            )
    assert isinstance(caught.value.reason, reason_type)


def test_post_wraps_malformed_reply_in_url_error():
    with _serve(_reply_garbage) as server:
        with pytest.raises(URLError) as caught:
            _post(
                server.url,
                b"data",
                {},
                _CLIENT_TIMEOUT_SEC,
                ssl.create_default_context(),
            )
    assert isinstance(caught.value.reason, HTTPException)


def test_post_returns_http_error_status():
    with _serve(_reply_unavailable) as server:
        assert _post(
            server.url,
            b"data",
            {},
            _CLIENT_TIMEOUT_SEC,
            ssl.create_default_context(),
        ) == (503, "Service Unavailable")


def test_post_does_not_wrap_url_error_twice():
    # Nothing listens on the port once the server is closed: urlopen raises
    # URLError itself while sending the request.
    with _serve(_reply_unavailable) as server:
        url = server.url
    with pytest.raises(URLError) as caught:
        _post(url, b"data", {}, _CLIENT_TIMEOUT_SEC, ssl.create_default_context())
    assert isinstance(caught.value.reason, ConnectionRefusedError)


# ── exporters ─────────────────────────────────────────────────────────────────


@pytest.mark.parametrize(
    "misbehave",
    [
        pytest.param(_drop_connection, id="dropped"),
        pytest.param(_reset_connection, id="reset"),
    ],
)
@pytest.mark.parametrize("exporter_class, module, batch, failure", _EXPORTERS)
def test_export_retries_lost_connection_then_fails(
    exporter_class, module, batch, failure, misbehave
):
    with _serve(misbehave) as server:
        exporter = exporter_class(endpoint=server.url, timeout=10)
        # Near-zero backoff, so every retry runs before the deadline.
        with patch(module + ".uniform", return_value=0.001), \
                _recorded_export_operation(exporter) as recorded:
            result = exporter.export(batch)
        exporter.shutdown()

    assert result == failure
    # Each attempt sends the request twice: _export retries a connection
    # error once at once, and the export loop retries with backoff.
    assert server.requests == 2 * _MAX_RETRYS
    assert isinstance(recorded.error, URLError)
    assert isinstance(recorded.error.reason, ConnectionResetError)


@pytest.mark.parametrize("exporter_class, module, batch, failure", _EXPORTERS)
def test_export_fails_on_reply_timeout_within_deadline(
    exporter_class, module, batch, failure
):
    with _serve(_reply_late) as server:
        exporter = exporter_class(endpoint=server.url, timeout=_CLIENT_TIMEOUT_SEC)
        with patch(module + ".uniform", return_value=0.001), \
                _recorded_export_operation(exporter) as recorded:
            started = time.monotonic()
            result = exporter.export(batch)
            elapsed = time.monotonic() - started
        exporter.shutdown()

    assert result == failure
    # The attempt waits for the whole export deadline, so no time is left for
    # another one; sending the request again would overrun the deadline.
    assert server.requests == 1
    assert elapsed < _CLIENT_TIMEOUT_SEC + 1
    assert isinstance(recorded.error, URLError)
    assert isinstance(recorded.error.reason, TimeoutError)
