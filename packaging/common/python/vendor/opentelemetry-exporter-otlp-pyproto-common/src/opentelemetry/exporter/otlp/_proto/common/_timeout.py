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
from math import inf, isfinite, isnan
from os import environ

_logger = getLogger(__name__)


def _timeout_from_env(name: str) -> float | None:
    """Return the timeout in seconds set by ``name``, or None to fall through.

    ``0`` means no limit and is returned as ``math.inf``. An unparseable,
    NaN, infinite, or negative value is logged and ignored.
    """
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
    if not isfinite(value) or value < 0:
        _logger.warning(
            "Ignoring %s=%r: the timeout must be a finite, non-negative "
            "number of seconds (0 means no limit).",
            name,
            raw,
        )
        return None
    return inf if value == 0 else value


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

    ``0`` and ``math.inf`` mean no limit and resolve to ``math.inf``.
    """
    if timeout is not None:
        if timeout == 0 or timeout == inf:
            return inf
        if isnan(timeout) or timeout < 0:
            _logger.warning(
                "Ignoring timeout=%r: the timeout must be a non-negative "
                "number of seconds (0 means no limit).",
                timeout,
            )
        else:
            return float(timeout)
    for name in env_vars:
        value = _timeout_from_env(name)
        if value is not None:
            return value
    return float(default)
