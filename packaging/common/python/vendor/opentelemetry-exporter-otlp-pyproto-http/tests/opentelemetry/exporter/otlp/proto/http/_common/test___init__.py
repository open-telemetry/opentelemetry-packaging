# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

from http.server import BaseHTTPRequestHandler, HTTPServer
from math import inf
from threading import Thread
from unittest.mock import Mock, patch
from urllib.error import URLError

import pytest

from opentelemetry.exporter.otlp.proto.http._common import (
    _is_request_too_large,
    _is_retryable,
    _load_session_from_envvar,
    _post,
)


# ── _is_request_too_large ─────────────────────────────────────────────────────

def test_is_request_too_large_over_limit():
    assert _is_request_too_large(b"12345", 4) is True


def test_is_request_too_large_at_limit():
    assert _is_request_too_large(b"12345", 5) is False


def test_is_request_too_large_zero_disables_limit():
    assert _is_request_too_large(b"12345", 0) is False


def test_is_request_too_large_negative_disables_limit():
    assert _is_request_too_large(b"12345", -1) is False


# ── _is_retryable ─────────────────────────────────────────────────────────────

def test_is_retryable_408():
    assert _is_retryable(408) is True


def test_is_retryable_500():
    assert _is_retryable(500) is True


def test_is_retryable_503():
    assert _is_retryable(503) is True


def test_is_retryable_599():
    assert _is_retryable(599) is True


def test_is_retryable_200():
    assert _is_retryable(200) is False


def test_is_retryable_404():
    assert _is_retryable(404) is False


def test_is_retryable_400():
    assert _is_retryable(400) is False


# ── _load_session_from_envvar ─────────────────────────────────────────────────

_CRED_ENVVAR = "OTEL_PYTHON_EXPORTER_OTLP_HTTP_TRACES_CREDENTIAL_PROVIDER"
_GENERIC_ENVVAR = "OTEL_PYTHON_EXPORTER_OTLP_HTTP_CREDENTIAL_PROVIDER"


def test_load_session_returns_none_when_no_env_var():
    with patch.dict("os.environ", {}, clear=True):
        result = _load_session_from_envvar(_CRED_ENVVAR)
    assert result is None


def test_load_session_raises_on_unknown_provider():
    with patch.dict("os.environ", {_GENERIC_ENVVAR: "nonexistent_provider"}):
        with pytest.raises(RuntimeError, match="not found in entry point"):
            _load_session_from_envvar(_CRED_ENVVAR)


def test_load_session_returns_value_from_provider():
    mock_session = Mock()
    mock_ep = Mock()
    mock_ep.load.return_value = lambda: mock_session

    with patch.dict("os.environ", {_GENERIC_ENVVAR: "my_provider"}):
        with patch(
            "opentelemetry.exporter.otlp.proto.http._common.entry_points",
            return_value=iter([mock_ep]),
        ):
            result = _load_session_from_envvar(_CRED_ENVVAR)
    assert result is mock_session


class _OkHandler(BaseHTTPRequestHandler):
    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        self.send_response(200)
        self.end_headers()

    def log_message(self, *args):
        pass


def test_post_with_infinite_timeout_sends_the_request():
    server = HTTPServer(("127.0.0.1", 0), _OkHandler)
    thread = Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        url = "http://127.0.0.1:{}/v1/traces".format(server.server_address[1])
        assert _post(url, b"data", {}, inf, None) == (200, "OK")
    finally:
        server.shutdown()
        server.server_close()


@pytest.mark.parametrize("timeout_sec", [0, -0.001, -inf])
def test_post_with_non_positive_timeout_raises_url_error(timeout_sec):
    # urlopen raises ValueError for a non-positive timeout, which the
    # exporters do not catch, so _post must report it as a timeout instead.
    with patch(
        "opentelemetry.exporter.otlp.proto.http._common.urlopen"
    ) as urlopen:
        with pytest.raises(URLError) as excinfo:
            _post("http://127.0.0.1:1/v1/traces", b"", {}, timeout_sec, None)
    assert isinstance(excinfo.value.reason, TimeoutError)
    urlopen.assert_not_called()
