# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

import math
from logging import getLogger

_logger = getLogger(__name__)

# 2**31 milliseconds, in whole seconds. Above it, Python 3.10 and 3.11 wrap
# socket timeouts instead of rejecting them: a timeout of (2**32 + 300) ms
# fires after 0.3 seconds. Larger values raise OverflowError once they no
# longer fit in the socket's own timeout type.
_MAX_TIMEOUT_SEC = 2147483


def _normalize_timeout(timeout: float, default: float) -> float:
    """Return the export timeout, in seconds, that the exporter will use.

    A timeout above ``_MAX_TIMEOUT_SEC`` cannot be passed to a socket, so it
    becomes ``math.inf``, which the transports treat as no limit. NaN is not a
    valid timeout and becomes ``default``. Both cases log a warning.
    """
    if math.isnan(timeout):
        _logger.warning(
            "Invalid export timeout %s seconds, using the default of %s seconds.",
            timeout,
            default,
        )
        return default
    if timeout > _MAX_TIMEOUT_SEC and timeout != math.inf:
        _logger.warning(
            "Export timeout %s seconds exceeds %s seconds, treating it as no timeout.",
            timeout,
            _MAX_TIMEOUT_SEC,
        )
        return math.inf
    return timeout
