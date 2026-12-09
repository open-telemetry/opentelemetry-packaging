#!/bin/sh

# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# Post-installation script for the opentelemetry metapackage, RPM only.
# Marks a first install for posttrans-meta-rpm.sh, which runs once the whole
# transaction is done and so knows whether the Python package came with it.
# The argument cannot tell the two apart there: rpm 4.16 passes 1 to posttrans
# on an upgrade too.
#
# Only shell builtins: /var/lib/rpm-state belongs to the filesystem package.

if [ "$1" = 1 ]; then
    : > /var/lib/rpm-state/opentelemetry-first-install
fi

exit 0
