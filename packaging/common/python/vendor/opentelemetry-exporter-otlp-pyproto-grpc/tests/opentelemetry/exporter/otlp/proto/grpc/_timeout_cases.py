# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

"""Export timeout resolution cases shared by the exporter test suites.

Each exporter's constructor must apply the same rules, so every exporter
test runs the whole table through ``assert_timeout_resolution``.
"""

from math import inf, nan
from unittest.mock import patch

_TIMEOUT_LOGGER = "opentelemetry.exporter.otlp._proto.common._timeout"
_GENERIC = "OTEL_EXPORTER_OTLP_TIMEOUT"
_UNSET = object()


def timeout_cases(signal_var=None):
    """Return (name, constructor timeout, environment, expected, warning).

    ``warning`` is a substring the logged warning must contain, or None when
    nothing may be logged. With ``signal_var`` None, only the generic
    variable is exercised (the gRPC base exporter reads nothing else).
    """
    g = _GENERIC
    cases = [
        ("default", _UNSET, {}, 10.0, None),
        ("argument None uses the default", None, {}, 10.0, None),
        ("generic variable", _UNSET, {g: "20"}, 20.0, None),
        ("fractional seconds", _UNSET, {g: "0.5"}, 0.5, None),
        ("argument wins over the environment", 3, {g: "20"}, 3.0, None),
        ("argument None uses the environment", None, {g: "20"}, 20.0, None),
        ("generic 0 means no limit", _UNSET, {g: "0"}, inf, None),
        ("argument 0 means no limit", 0, {g: "20"}, inf, None),
        ("argument inf means no limit", inf, {g: "20"}, inf, None),
        ("empty generic is unset", _UNSET, {g: ""}, 10.0, None),
        ("unparseable generic", _UNSET, {g: "ten"}, 10.0, f"{g}='ten'"),
        ("NaN generic", _UNSET, {g: "nan"}, 10.0, f"{g}='nan'"),
        ("inf generic", _UNSET, {g: "inf"}, 10.0, f"{g}='inf'"),
        ("-inf generic", _UNSET, {g: "-inf"}, 10.0, f"{g}='-inf'"),
        ("negative generic", _UNSET, {g: "-5"}, 10.0, f"{g}='-5'"),
        ("negative argument", -1, {g: "20"}, 20.0, "timeout=-1"),
        ("NaN argument", nan, {}, 10.0, "timeout=nan"),
        ("-inf argument", -inf, {}, 10.0, "timeout=-inf"),
    ]
    if signal_var is None:
        return cases
    s = signal_var
    return cases + [
        ("signal variable", _UNSET, {s: "7"}, 7.0, None),
        ("signal variable wins over generic", _UNSET, {s: "7", g: "20"}, 7.0, None),
        ("argument wins over signal variable", 3, {s: "7"}, 3.0, None),
        ("signal 0 means no limit", _UNSET, {s: "0", g: "20"}, inf, None),
        ("empty signal falls through", _UNSET, {s: "", g: "20"}, 20.0, None),
        # An invalid signal-specific value falls through to the generic one.
        ("unparseable signal falls through", _UNSET, {s: "ten", g: "20"}, 20.0, f"{s}='ten'"),
        ("NaN signal falls through", _UNSET, {s: "nan", g: "20"}, 20.0, f"{s}='nan'"),
        ("inf signal falls through", _UNSET, {s: "inf", g: "20"}, 20.0, f"{s}='inf'"),
        ("negative signal falls through", _UNSET, {s: "-1", g: "20"}, 20.0, f"{s}='-1'"),
        ("negative signal falls to default", _UNSET, {s: "-1"}, 10.0, f"{s}='-1'"),
        ("negative argument falls to signal", -1, {s: "7"}, 7.0, "timeout=-1"),
    ]


def assert_timeout_resolution(test, make_exporter, signal_var=None):
    """Check every case against exporters built by ``make_exporter(**kwargs)``."""
    for name, timeout, env, expected, warning in timeout_cases(signal_var):
        with test.subTest(name):
            kwargs = {} if timeout is _UNSET else {"timeout": timeout}
            logs = (
                test.assertLogs(_TIMEOUT_LOGGER, "WARNING")
                if warning
                else test.assertNoLogs(_TIMEOUT_LOGGER, "WARNING")
            )
            with patch.dict("os.environ", env, clear=True), logs as captured:
                exporter = make_exporter(**kwargs)
            try:
                test.assertEqual(exporter._timeout, expected)
                if warning:
                    test.assertIn(warning, "\n".join(captured.output))
            finally:
                exporter.shutdown()
