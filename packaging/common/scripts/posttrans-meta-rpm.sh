#!/bin/sh

# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# Post-transaction script for the opentelemetry metapackage, RPM only.
# The metapackage recommends the Python package only when a Python version it
# supports is installed, so on a host such as EL 9, whose python3 is 3.9, the
# Python package is left out. This says so, on the first install only.
#
# Besides shell builtins, this runs rpm and rm, which every RPM host has: rpm
# requires coreutils.

flag=/var/lib/rpm-state/opentelemetry-first-install

if [ -e "$flag" ]; then
    rm -f "$flag"
    if ! rpm -q --quiet --whatprovides opentelemetry-python-autoinstrumentation1; then
        echo "opentelemetry: opentelemetry-python-autoinstrumentation was not installed, because no supported Python version is installed." >&2
        echo "opentelemetry: See https://opentelemetry.io/docs/platforms/linux/installation/" >&2
    fi
fi

exit 0
