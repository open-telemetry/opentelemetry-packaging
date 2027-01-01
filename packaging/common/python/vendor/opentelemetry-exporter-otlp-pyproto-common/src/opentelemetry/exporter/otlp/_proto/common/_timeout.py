# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

"""Export timeout resolution shared by the OTLP HTTP and gRPC exporters.

Follows the "Timeout" rules of the configuration specification
(specification/configuration/common.md): a timeout of ``0`` means no limit,
and a negative or unparseable value is warned about and ignored. Values are
in seconds, as in the upstream Python exporters, not in milliseconds as the
specification prescribes for environment variables.
"""

from __future__ import annotations

from collections.abc import Iterable
from logging import getLogger
from math import inf
from os import environ

_logger = getLogger(__name__)

# 2**31 milliseconds, in whole seconds. Above it, Python 3.10 and 3.11 wrap
# socket timeouts instead of rejecting them: a timeout of (2**32 + 300) ms
# fires after 0.3 seconds. Larger values raise OverflowError once they no
# longer fit in the socket's own timeout type.
_MAX_TIMEOUT_SEC = 2147483


def _validate(source: str, raw: object, value: float) -> float | None:
    """Return ``value`` as the timeout to use, or None to fall through.

    ``0`` and ``inf`` mean no limit and are returned as ``math.inf``, and so
    is a value above ``_MAX_TIMEOUT_SEC``, with a warning, because a socket
    cannot take it. NaN and negative values are logged and ignored.
    """
    # "not >= 0" rejects NaN as well as negative values, and unlike
    # math.isnan it does not raise OverflowError for a huge int.
    if not value >= 0:
        _logger.warning(
            "Ignoring %s=%r: the timeout must be a non-negative "
            "number of seconds (0 means no limit).",
            source,
            raw,
        )
        return None
    if value == 0 or value == inf:
        return inf
    if value > _MAX_TIMEOUT_SEC:
        _logger.warning(
            "Export timeout %s seconds exceeds %s seconds, treating it as no timeout.",
            value,
            _MAX_TIMEOUT_SEC,
        )
        return inf
    return float(value)


def _timeout_from_env(name: str) -> float | None:
    """Return the timeout in seconds set by ``name``, or None to fall through."""
    raw = environ.get(name)
    if raw is None or not raw.strip():
        return None
    try:
        value = float(raw)
    except ValueError:
        _logger.warning(
            "Ignoring %s=%r: not a number of seconds.", name, raw
        )
        return None
    return _validate(name, raw, value)


def resolve_timeout(
    timeout: float | None,
    env_vars: Iterable[str],
    default: float,
) -> float:
    """Resolve an exporter's export timeout, in seconds.

    The sources are tried in order: the ``timeout`` constructor argument,
    then each environment variable in ``env_vars`` (most specific first),
    then ``default``. A source that is unset or invalid falls through to the
    next one; an invalid one is logged first.

    ``0`` and ``math.inf`` mean no limit and resolve to ``math.inf``. A
    timeout above ``_MAX_TIMEOUT_SEC`` cannot be passed to a socket, so it
    also resolves to ``math.inf``, with a warning.
    """
    if timeout is not None:
        value = _validate("timeout", timeout, timeout)
        if value is not None:
            return value
    for name in env_vars:
        value = _timeout_from_env(name)
        if value is not None:
            return value
    return float(default)
