# Copyright The OpenTelemetry Authors
# SPDX-License-Identifier: Apache-2.0

# Makefile for orchestrating OpenTelemetry Linux package builds.
#
# Packages are built the way the Open Build Service (OBS) builds them: Go writes
# a spec and a source archive with the staged payload per component (the OBS
# sources), and debbuild or rpmbuild builds the spec in a container. Upstream
# artifacts (libotelinject.so, Java agent, Node.js agent, .NET agent, Python
# wheels) are fetched as pre-built releases while the sources are written (npm
# is needed for Node.js, pip for Python).

SHELL = /bin/bash
.SHELLFLAGS = -o pipefail -c

# ============================================================================
# Variables
# ============================================================================

# Target CPU architecture (amd64 or arm64). The packages are built in a
# container for this platform, so an architecture other than the host's needs
# QEMU registered with binfmt_misc (see CONTRIBUTING.md).
ARCH ?= amd64

# Export ARCH so the integration tests (go test) build and run their containers
# for the same architecture the packages were built for. Without this, Docker
# builds images for the host architecture (e.g. arm64 on Apple Silicon) and
# package installation fails against amd64 packages.
export ARCH

# Container engine (auto-detects podman or docker).
CONTAINER_ENGINE ?= $(shell command -v podman 2>/dev/null || command -v docker 2>/dev/null)

# Directory for local APT/YUM repos used in integration testing.
LOCAL_REPO_DIR := $(CURDIR)/build/local-repo

# Upstream version pin of the injector, the package the lifecycle tests upgrade.
# Read the way cmd/package-metadata reads it, without a go run on every make
# invocation.
INJECTOR_VERSION := $(shell sed -n 's/^v\{0,1\}\([0-9][^[:space:]]*\)[[:space:]]*$$/\1/p' packaging/common/injector/release.txt)

# Synthetic higher version for the upgrade lifecycle tests. Appending ".1"
# sorts higher than INJECTOR_VERSION under both dpkg and rpm version comparison.
NEXT_VERSION ?= $(INJECTOR_VERSION).1

# Export NEXT_VERSION so the lifecycle tests can assert the upgraded version.
export NEXT_VERSION

# Version of the mock acme-java-autoinstrumentation vendor package. It has its
# own versioning scheme and is never compared against upstream versions.
VENDOR_VERSION ?= 1.0.0

# Marker line the next-version injector build ships in default_env.conf. The
# lifecycle tests assert on it; keep in sync with packaging/tests/lifecycle.
NEXT_CONFIG_MARKER := OTEL_TEST_NEXT_CONFIG_MARKER=1

# Components that have packages.
COMPONENTS := injector java nodejs dotnet python ruby meta

# Languages that have integration tests (meta is excluded).
TEST_LANGUAGES := java nodejs dotnet python ruby

IMAGE_VERSION = $(shell go run ./cmd/package-metadata -component $* -field version)
IMAGE_PACKAGE = $(shell go run ./cmd/package-metadata -component $* -field package)
IMAGE_REF = ghcr.io/open-telemetry/opentelemetry-packaging/$(IMAGE_PACKAGE):$(IMAGE_VERSION)
IMAGE_CONTEXT = build/images/$*

# ============================================================================
# Build tools
# ============================================================================

# Cross-compiles the otel-config-check validator that ships inside the Python
# package. Pure Go with CGO disabled, so any build host produces the
# linux/$(ARCH) binary; go build is incremental, so running this before every
# package build is cheap.
#
# -trimpath keeps the build directory out of the binary, and -buildvcs=false
# keeps the commit out of it: go build stamps vcs.revision and vcs.time into a
# main package built from a git clone, which would make the binary, and so the
# Python source archive that bundles it, differ at every commit. The OBS
# sources must be byte-identical when their inputs have not changed, or every
# upload commits a new revision and releases an identical package.
.PHONY: otel-config-check
otel-config-check:
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) go build -trimpath -buildvcs=false -o build/bin/otel-config-check-$(ARCH) ./cmd/otel-config-check

# ============================================================================
# Package images
# ============================================================================

.PHONY: images
.PRECIOUS: image-packages-% image-%
images:
	@set -e; components="$$(go run ./cmd/package-metadata -field components)"; \
	for component in $$components; do \
		$(MAKE) image-$$component; \
	done

# The image holds what OBS ships: the component's DEB, built from its OBS
# sources with debbuild. The sources stay in build/obs-sources-<component>,
# outside the image context that CI uploads.
image-packages-%:
	go run ./cmd/package-metadata -component $*
	$(MAKE) --no-print-directory deb-package-$* COMPONENT_DEB_OUTPUT_DIR=$(CURDIR)/$(IMAGE_CONTEXT)/$(ARCH)

image-%: image-packages-%
	$(CONTAINER_ENGINE) build --platform "linux/$(ARCH)" \
		--build-arg TARGETARCH="$(ARCH)" --build-arg PACKAGE=$(IMAGE_PACKAGE) \
		-f packaging/images/Dockerfile -t $(IMAGE_REF) $(IMAGE_CONTEXT)

# -count=1 because the container image is not an input Go's test cache tracks:
# the test reaches it through the container engine, so a rebuilt or retagged
# image would otherwise replay a stale PASS.
integration-test-image-%: image-%
	IMAGE_COMPONENT=$* IMAGE_REF=$(IMAGE_REF) IMAGE_PACKAGES_DIR=$(IMAGE_CONTEXT)/$(ARCH) \
		CONTAINER_ENGINE=$(CONTAINER_ENGINE) go test -v -count=1 -timeout 5m ./packaging/tests/images/

# ============================================================================
# Sources for the Open Build Service (DEB and RPM)
# ============================================================================

# The Open Build Service builds the DEB packages with debbuild and the RPM ones with rpmbuild, one OBS package per component, and its builds have no network access.
# So the payload is staged here, for every architecture, into each component's source archive, and the generated spec only copies it into place.
OBS_SOURCES_DIR ?= build/obs-sources

# Cross-compiles otel-config-check for every supported architecture. Source
# packages carry the payload of all of them, and the Python payload bundles the
# binary, so they need it for all of them whatever ARCH says. The list comes
# from the generator rather than being spelled out here, so that adding an
# architecture to builder.Architectures is the only edit it takes.
.PHONY: otel-config-check-all
otel-config-check-all:
	@set -e; for arch in $$(go run ./cmd/build-spec/obs -print-architectures); do \
		$(MAKE) --no-print-directory otel-config-check ARCH=$$arch; \
	done

# Writes $(OBS_SOURCES_DIR)/<package>/ with the spec and source archive
# of every component; obs-sources-<component> writes one. Each package takes the
# version of the upstream agent it ships: on OBS every package is versioned and
# released on its own.
.PHONY: obs-sources
obs-sources: otel-config-check-all
	go run ./cmd/build-spec/obs -output $(OBS_SOURCES_DIR)

.PHONY: obs-sources-%
obs-sources-%: otel-config-check-all
	go run ./cmd/build-spec/obs -component $* -output $(OBS_SOURCES_DIR)

# Writes the OBS sources of one component twice, with the same
# SOURCE_DATE_EPOCH, and fails unless the two outputs are byte-identical. OBS
# rebuilds and releases a package whenever its committed archive changes, so an
# archive that differs between two generations of an unchanged payload means a
# new release of identical content on every run that selects the component.
REPRODUCIBLE_SOURCES_DIR ?= build/obs-sources-reproducible
REPRODUCIBLE_SOURCE_DATE_EPOCH ?= 1700000000

.PHONY: check-reproducible-obs-sources-%
check-reproducible-obs-sources-%: otel-config-check-all
	@rm -rf $(REPRODUCIBLE_SOURCES_DIR)/$*
	@set -e; for run in first second; do \
		SOURCE_DATE_EPOCH=$(REPRODUCIBLE_SOURCE_DATE_EPOCH) \
			go run ./cmd/build-spec/obs -component $* -output $(REPRODUCIBLE_SOURCES_DIR)/$*/$$run; \
	done
	@if ! diff -r $(REPRODUCIBLE_SOURCES_DIR)/$*/first $(REPRODUCIBLE_SOURCES_DIR)/$*/second; then \
		echo "error: two generations of the $* OBS sources differ"; \
		exit 1; \
	fi
	@echo "The $* OBS sources are reproducible."

# Builds the generated specs with debbuild in a container, the way OBS does.
#
# Everything else about the DEB source path is asserted against the text of the
# generated spec, which cannot catch the spec being wrong in a way debbuild
# agrees with: the umask overrides name macros internal to debbuild, and a
# release that renamed one would leave the assertions passing and the packages
# shipping group-writable directories. This builds the spec instead, and
# integration-test-deb-rebuild runs the metadata tests over the result.
#
# DEB_REBUILD_IMAGE selects the build distribution. Debian and Ubuntu differ in
# the compression dpkg-deb defaults to, and in little else here.
DEB_REBUILD_IMAGE ?= debian@sha256:268fb24c39bca92d326dd83ea3abebe4a3f7751c804ffef23bb6d857dd343ff8 # debian:12
DEB_REBUILD_OUTPUT_DIR ?= $(CURDIR)/build/deb-rebuild

# Pinned, so that an upstream change to the macros the specs rely on fails on a
# commit that moves it rather than on an unrelated one.
DEBBUILD_VERSION ?= 24.12.0

.PHONY: deb-rebuild-container
deb-rebuild-container:
	@if [ -z "$$(ls $(OBS_SOURCES_DIR)/*/*.spec 2>/dev/null)" ]; then \
		echo "error: no spec found in $(OBS_SOURCES_DIR). Run \`make obs-sources\` first."; \
		exit 1; \
	fi
	@rm -rf $(DEB_REBUILD_OUTPUT_DIR)
	@mkdir -p $(DEB_REBUILD_OUTPUT_DIR)
	$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(abspath $(OBS_SOURCES_DIR)):/sources:ro \
		-v $(DEB_REBUILD_OUTPUT_DIR):/out \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		$(DEB_REBUILD_IMAGE) \
		/scripts/debbuild-rebuild.sh /sources /out $(DEBBUILD_VERSION)

# Runs the metadata tests over the debbuild output.
.PHONY: integration-test-deb-rebuild
integration-test-deb-rebuild: deb-rebuild-container
	PACKAGES_DIR=$(DEB_REBUILD_OUTPUT_DIR) go test -v -timeout 5m -run TestDeb ./packaging/tests/metadata/

# Builds the same generated specs with rpmbuild in a container, the way OBS does for the RPM repositories, and runs the RPM metadata tests over the result.
#
# RPM_REBUILD_IMAGE selects the build distribution; almalinux:9 exercises the oldest rpm (4.16) the specs have to parse under.
RPM_REBUILD_IMAGE ?= registry.fedoraproject.org/fedora@sha256:98b558564d3510363f0f706a44b1ee9de461b030373d741c5729ae3f24d8cb26 # fedora:44
RPM_REBUILD_OUTPUT_DIR ?= $(CURDIR)/build/rpm-rebuild

.PHONY: obs-rpm-rebuild-container
obs-rpm-rebuild-container:
	@if [ -z "$$(ls $(OBS_SOURCES_DIR)/*/*.spec 2>/dev/null)" ]; then \
		echo "error: no spec found in $(OBS_SOURCES_DIR). Run \`make obs-sources\` first."; \
		exit 1; \
	fi
	@rm -rf $(RPM_REBUILD_OUTPUT_DIR)
	@mkdir -p $(RPM_REBUILD_OUTPUT_DIR)
	$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(abspath $(OBS_SOURCES_DIR)):/sources:ro \
		-v $(RPM_REBUILD_OUTPUT_DIR):/out \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		$(RPM_REBUILD_IMAGE) \
		/scripts/rpm-obs-rebuild.sh /sources /out

.PHONY: integration-test-obs-rpm-rebuild
integration-test-obs-rpm-rebuild: obs-rpm-rebuild-container
	PACKAGES_DIR=$(RPM_REBUILD_OUTPUT_DIR) go test -v -timeout 5m -run TestRpm ./packaging/tests/metadata/

# ============================================================================
# Packages
# ============================================================================

# Shortcuts that build the DEB and RPM packages the way OBS does: write the OBS
# sources, then build their specs with debbuild or rpmbuild in a container. The
# packages land in $(DEB_REBUILD_OUTPUT_DIR) and $(RPM_REBUILD_OUTPUT_DIR), where
# the local test repositories pick them up.
#
# The rebuild runs in the recipe rather than as a second prerequisite: make -j
# would otherwise start it before the sources it builds exist.
.PHONY: packages
packages: deb-packages rpm-packages

.PHONY: deb-packages
deb-packages: obs-sources
	$(MAKE) --no-print-directory deb-rebuild-container

.PHONY: rpm-packages
rpm-packages: obs-sources
	$(MAKE) --no-print-directory obs-rpm-rebuild-container

# One component. The rebuild containers build every spec in their sources
# directory and empty their output directory first, so a component gets
# directories of its own and leaves the full build alone.
COMPONENT_SOURCES_DIR = build/obs-sources-$*
COMPONENT_DEB_OUTPUT_DIR ?= $(CURDIR)/build/deb-rebuild-$*
COMPONENT_RPM_OUTPUT_DIR ?= $(CURDIR)/build/rpm-rebuild-$*

.PHONY: deb-package-%
deb-package-%:
	@rm -rf $(COMPONENT_SOURCES_DIR)
	$(MAKE) --no-print-directory obs-sources-$* OBS_SOURCES_DIR=$(COMPONENT_SOURCES_DIR)
	$(MAKE) --no-print-directory deb-rebuild-container OBS_SOURCES_DIR=$(COMPONENT_SOURCES_DIR) \
		DEB_REBUILD_OUTPUT_DIR=$(COMPONENT_DEB_OUTPUT_DIR)

.PHONY: rpm-package-%
rpm-package-%:
	@rm -rf $(COMPONENT_SOURCES_DIR)
	$(MAKE) --no-print-directory obs-sources-$* OBS_SOURCES_DIR=$(COMPONENT_SOURCES_DIR)
	$(MAKE) --no-print-directory obs-rpm-rebuild-container OBS_SOURCES_DIR=$(COMPONENT_SOURCES_DIR) \
		RPM_REBUILD_OUTPUT_DIR=$(COMPONENT_RPM_OUTPUT_DIR)

# ============================================================================
# Local Package Repositories for Testing
# ============================================================================

.PHONY: local-apt-repo
local-apt-repo:
	$(call require-packages,$(DEB_REBUILD_OUTPUT_DIR),deb,deb-packages)
	@echo "Creating local APT repository in $(LOCAL_REPO_DIR)/apt"
	@mkdir -p $(LOCAL_REPO_DIR)/apt/pool
	@cp $(DEB_REBUILD_OUTPUT_DIR)/*.deb $(LOCAL_REPO_DIR)/apt/pool/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/apt:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		debian:12 /scripts/generate-apt-repo.sh /repo
	@echo ""
	@echo "APT repository created at $(LOCAL_REPO_DIR)/apt"
	@echo ""
	@echo "To test in a container:"
	@echo "  docker run --platform linux/$(ARCH) -v $(LOCAL_REPO_DIR)/apt:/local-repo -it debian:12 bash"
	@echo ""
	@echo "Then inside the container:"
	@echo "  echo 'deb [trusted=yes] file:///local-repo stable main' > /etc/apt/sources.list.d/local.list"
	@echo "  apt-get update"
	@echo "  apt-get install opentelemetry"

.PHONY: local-rpm-repo
local-rpm-repo:
	$(call require-packages,$(RPM_REBUILD_OUTPUT_DIR),rpm,rpm-packages)
	@echo "Creating local RPM repository in $(LOCAL_REPO_DIR)/rpm"
	@mkdir -p $(LOCAL_REPO_DIR)/rpm/packages
	@cp $(RPM_REBUILD_OUTPUT_DIR)/*.rpm $(LOCAL_REPO_DIR)/rpm/packages/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/rpm:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		fedora:41 /scripts/generate-rpm-repo.sh /repo
	@echo ""
	@echo "RPM repository created at $(LOCAL_REPO_DIR)/rpm"
	@echo ""
	@echo "To test in a container:"
	@echo "  docker run --platform linux/$(ARCH) -v $(LOCAL_REPO_DIR)/rpm:/local-repo -it fedora:41 bash"
	@echo ""
	@echo "Then inside the container:"
	@echo "  echo -e '[local]\nname=Local\nbaseurl=file:///local-repo/packages\nenabled=1\ngpgcheck=0' > /etc/yum.repos.d/local.repo"
	@echo "  dnf install opentelemetry"

.PHONY: local-repos
local-repos: local-apt-repo local-rpm-repo
	@echo "All local repositories created in $(LOCAL_REPO_DIR)"

# Stage a modified copy of packaging/ so the next-version injector ships a
# changed default_env.conf. Both dpkg and rpm skip conffile-conflict handling
# entirely when old and new pristine contents are identical, so the upgrade
# lifecycle tests need the next build to actually change the config file.
.PHONY: next-packaging-dir
next-packaging-dir:
	@rm -rf build/packaging-next
	@mkdir -p build
	@cp -R packaging build/packaging-next
	@printf '\n# Added by the next-version test build\n$(NEXT_CONFIG_MARKER)\n' \
		>> build/packaging-next/common/injector/default_env.conf

# The next-version injector (lifecycle upgrade tests) and the mock vendor
# package (vendor replacement tests) are built like every other package: OBS
# sources, then debbuild or rpmbuild. Each gets its own sources and output
# directories, because the rebuild containers build every spec they find and
# empty their output directory first.
NEXT_SOURCES_DIR := build/obs-sources-next
VENDOR_SOURCES_DIR := build/obs-sources-vendor
DEB_NEXT_OUTPUT_DIR ?= $(CURDIR)/build/deb-rebuild-next
RPM_NEXT_OUTPUT_DIR ?= $(CURDIR)/build/rpm-rebuild-next
DEB_VENDOR_OUTPUT_DIR ?= $(CURDIR)/build/deb-rebuild-vendor
RPM_VENDOR_OUTPUT_DIR ?= $(CURDIR)/build/rpm-rebuild-vendor

.PHONY: next-obs-sources
next-obs-sources: next-packaging-dir
	go run ./cmd/build-spec/obs -component injector -version $(NEXT_VERSION) \
		-packaging-dir build/packaging-next -output $(NEXT_SOURCES_DIR)

.PHONY: deb-next-package
deb-next-package: next-obs-sources
	$(MAKE) --no-print-directory deb-rebuild-container OBS_SOURCES_DIR=$(NEXT_SOURCES_DIR) \
		DEB_REBUILD_OUTPUT_DIR=$(DEB_NEXT_OUTPUT_DIR)

.PHONY: rpm-next-package
rpm-next-package: next-obs-sources
	$(MAKE) --no-print-directory obs-rpm-rebuild-container OBS_SOURCES_DIR=$(NEXT_SOURCES_DIR) \
		RPM_REBUILD_OUTPUT_DIR=$(RPM_NEXT_OUTPUT_DIR)

.PHONY: vendor-obs-sources
vendor-obs-sources:
	go run ./packaging/tests/vendor/mkvendor -version $(VENDOR_VERSION) -output $(VENDOR_SOURCES_DIR)

.PHONY: deb-vendor-package
deb-vendor-package: vendor-obs-sources
	$(MAKE) --no-print-directory deb-rebuild-container OBS_SOURCES_DIR=$(VENDOR_SOURCES_DIR) \
		DEB_REBUILD_OUTPUT_DIR=$(DEB_VENDOR_OUTPUT_DIR)

.PHONY: rpm-vendor-package
rpm-vendor-package: vendor-obs-sources
	$(MAKE) --no-print-directory obs-rpm-rebuild-container OBS_SOURCES_DIR=$(VENDOR_SOURCES_DIR) \
		RPM_REBUILD_OUTPUT_DIR=$(RPM_VENDOR_OUTPUT_DIR)

# Every package the integration tests of one format install.
.PHONY: deb-test-packages
deb-test-packages: deb-packages deb-next-package deb-vendor-package

.PHONY: rpm-test-packages
rpm-test-packages: rpm-packages rpm-next-package rpm-vendor-package

# The architecture name each format gives $(ARCH) in package file names.
RPM_ARCH = $(if $(filter arm64,$(ARCH)),aarch64,x86_64)

# The files the packages are built from: changes.PackageInputs, the spec
# generator, the rebuild scripts, and the mock vendor package's generator.
PACKAGE_INPUTS := packaging/builder packaging/payload packaging/common \
	packaging/repo packaging/tests/vendor/mkvendor cmd/build-spec cmd/otel-config-check \
	Makefile go.mod go.sum .go-version NOTICE

# Set to 1 to install packages that are older than their inputs. CI sets it: a
# job that downloads its packages has nothing to compare their age against.
PREBUILT_PACKAGES ?=

# Fails unless directory $(1) holds a .$(2) package, naming the target $(3)
# that builds it. The local repositories copy packages; they do not build them,
# so that a CI job that downloaded them does not rebuild everything.
#
# Because nothing rebuilds them, it also fails when a package was built for an
# architecture other than $(ARCH), and, unless PREBUILT_PACKAGES is set, when a
# package input changed after the oldest package was built: the tests would
# otherwise install stale packages and pass or fail with no hint why.
define require-packages
	@if [ -z "$$(ls $(1)/*.$(2) 2>/dev/null)" ]; then \
		echo "error: no $(2) package found in $(1). Run \`make $(3)\` first."; \
		exit 1; \
	fi
	@for package in $(1)/*.$(2); do \
		case "$$package" in \
			*_$(ARCH).deb|*_all.deb|*.$(RPM_ARCH).rpm|*.noarch.rpm) ;; \
			*) echo "error: $$package was not built for $(ARCH). Run \`make $(3) ARCH=$(ARCH)\` first."; exit 1 ;; \
		esac; \
	done
	@if [ -z "$(PREBUILT_PACKAGES)" ]; then \
		oldest="$$(ls -tr $(1)/*.$(2) | head -n 1)"; \
		changed="$$(find $(PACKAGE_INPUTS) -type f -newer "$$oldest" | head -n 1)"; \
		if [ -n "$$changed" ]; then \
			echo "error: $$changed changed after the packages in $(1) were built. Run \`make $(3)\` first, or set PREBUILT_PACKAGES=1 to install them anyway."; \
			exit 1; \
		fi; \
	fi
endef

.PHONY: local-apt-repo-next
local-apt-repo-next:
	$(call require-packages,$(DEB_NEXT_OUTPUT_DIR),deb,deb-next-package)
	@echo "Creating next-version APT repository in $(LOCAL_REPO_DIR)/apt-next"
	@mkdir -p $(LOCAL_REPO_DIR)/apt-next/pool
	@cp $(DEB_NEXT_OUTPUT_DIR)/*.deb $(LOCAL_REPO_DIR)/apt-next/pool/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/apt-next:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		debian:12 /scripts/generate-apt-repo.sh /repo

.PHONY: local-rpm-repo-next
local-rpm-repo-next:
	$(call require-packages,$(RPM_NEXT_OUTPUT_DIR),rpm,rpm-next-package)
	@echo "Creating next-version RPM repository in $(LOCAL_REPO_DIR)/rpm-next"
	@mkdir -p $(LOCAL_REPO_DIR)/rpm-next/packages
	@cp $(RPM_NEXT_OUTPUT_DIR)/*.rpm $(LOCAL_REPO_DIR)/rpm-next/packages/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/rpm-next:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		fedora:41 /scripts/generate-rpm-repo.sh /repo

.PHONY: local-apt-vendor-repo
local-apt-vendor-repo:
	$(call require-packages,$(DEB_VENDOR_OUTPUT_DIR),deb,deb-vendor-package)
	@echo "Creating vendor APT repository in $(LOCAL_REPO_DIR)/apt-vendor"
	@mkdir -p $(LOCAL_REPO_DIR)/apt-vendor/pool
	@cp $(DEB_VENDOR_OUTPUT_DIR)/*.deb $(LOCAL_REPO_DIR)/apt-vendor/pool/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/apt-vendor:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		debian:12 /scripts/generate-apt-repo.sh /repo

.PHONY: local-rpm-vendor-repo
local-rpm-vendor-repo:
	$(call require-packages,$(RPM_VENDOR_OUTPUT_DIR),rpm,rpm-vendor-package)
	@echo "Creating vendor RPM repository in $(LOCAL_REPO_DIR)/rpm-vendor"
	@mkdir -p $(LOCAL_REPO_DIR)/rpm-vendor/packages
	@cp $(RPM_VENDOR_OUTPUT_DIR)/*.rpm $(LOCAL_REPO_DIR)/rpm-vendor/packages/
	@$(CONTAINER_ENGINE) run --rm --platform linux/$(ARCH) \
		-v $(LOCAL_REPO_DIR)/rpm-vendor:/repo \
		-v $(CURDIR)/packaging/repo:/scripts:ro \
		fedora:41 /scripts/generate-rpm-repo.sh /repo

# ============================================================================
# Integration Tests (testcontainers)
# ============================================================================

# Ryuk (the testcontainers reaper) does not work with Podman. Tests use
# t.Cleanup for container teardown, so disabling it is safe.
export TESTCONTAINERS_RYUK_DISABLED = true

# Writes the OBS sources, then builds them with debbuild and rpmbuild and runs
# the metadata tests over both. The rebuilds run in the recipe so that make -j
# cannot start them before the sources they build exist.
.PHONY: integration-test-metadata
integration-test-metadata: obs-sources
	$(MAKE) --no-print-directory integration-test-deb-rebuild
	$(MAKE) --no-print-directory integration-test-obs-rpm-rebuild

.PHONY: integration-test-images
integration-test-images:
	@set -e; components="$$(go run ./cmd/package-metadata -field components)"; \
	for component in $$components; do \
		$(MAKE) integration-test-image-$$component; \
	done

.PHONY: integration-tests
integration-tests: local-repos local-apt-repo-next local-rpm-repo-next \
	local-apt-vendor-repo local-rpm-vendor-repo integration-test-images
	go test -v -timeout 30m ./packaging/tests/...

.PHONY: integration-test-deb-java
integration-test-deb-java: local-apt-repo
	go test -v -timeout 30m -run '/deb' ./packaging/tests/java/

.PHONY: integration-test-deb-nodejs
integration-test-deb-nodejs: local-apt-repo
	go test -v -timeout 30m -run '/deb' ./packaging/tests/nodejs/

.PHONY: integration-test-deb-dotnet
integration-test-deb-dotnet: local-apt-repo
	go test -v -timeout 30m -run '/deb' ./packaging/tests/dotnet/

.PHONY: integration-test-deb-python
integration-test-deb-python: local-apt-repo
	go test -v -timeout 30m -run '/deb' ./packaging/tests/python/

.PHONY: integration-test-deb-ruby
integration-test-deb-ruby: local-apt-repo
	go test -v -timeout 30m -run '/deb' ./packaging/tests/ruby/

# Pure-Python gRPC transport (_pygrpc) against otelsink (host-side, no
# containers). Runs against the vendored pyproto-grpc package by default;
# PYGRPC_SRC_DIR overrides the source tree (e.g. a fork checkout).
.PHONY: pyproto-grpc-integration-tests
pyproto-grpc-integration-tests:
	go test -v -timeout 5m ./packaging/tests/pyprotogrpc/

.PHONY: integration-test-rpm-java
integration-test-rpm-java: local-rpm-repo
	go test -v -timeout 30m -run '/rpm' ./packaging/tests/java/

.PHONY: integration-test-rpm-nodejs
integration-test-rpm-nodejs: local-rpm-repo
	go test -v -timeout 30m -run '/rpm' ./packaging/tests/nodejs/

.PHONY: integration-test-rpm-dotnet
integration-test-rpm-dotnet: local-rpm-repo
	go test -v -timeout 30m -run '/rpm' ./packaging/tests/dotnet/

.PHONY: integration-test-rpm-python
integration-test-rpm-python: local-rpm-repo
	go test -v -timeout 30m -run '/rpm' ./packaging/tests/python/

.PHONY: integration-test-rpm-ruby
integration-test-rpm-ruby: local-rpm-repo
	go test -v -timeout 30m -run '/rpm' ./packaging/tests/ruby/

# Runs sitecustomize.py under every Python interpreter generation the injector
# may hit. Needs a container engine but no built packages or local repos.
.PHONY: integration-test-sitecustomize
integration-test-sitecustomize:
	go test -v -timeout 30m -run 'TestSitecustomizePythonVersionCompatibility' ./packaging/tests/python/

.PHONY: integration-test-deb-lifecycle
integration-test-deb-lifecycle: local-apt-repo local-apt-repo-next
	go test -v -timeout 30m -run 'TestLifecycle/deb' ./packaging/tests/lifecycle/

.PHONY: integration-test-rpm-lifecycle
integration-test-rpm-lifecycle: local-rpm-repo local-rpm-repo-next
	go test -v -timeout 30m -run 'TestLifecycle/rpm' ./packaging/tests/lifecycle/

.PHONY: integration-test-deb-vendor
integration-test-deb-vendor: local-apt-repo local-apt-vendor-repo
	go test -v -timeout 30m -run 'TestVendorReplacement/deb' ./packaging/tests/vendor/

.PHONY: integration-test-rpm-vendor
integration-test-rpm-vendor: local-rpm-repo local-rpm-vendor-repo
	go test -v -timeout 30m -run 'TestVendorReplacement/rpm' ./packaging/tests/vendor/

# ============================================================================
# Unit Tests
# ============================================================================

# Unit tests for Go commands, the package builder, and package-image
# configuration. The package-metadata tests construct git histories, so git must
# be on PATH; no containers or network access are needed.
.PHONY: go-unit-tests
go-unit-tests:
	go test -v ./cmd/... ./packaging/builder/ ./packaging/payload/ ./packaging/images/ ./packaging/changes/ ./packaging/obs/ ./pkg/mirror/

# Unit tests for register.js, the Node.js entry point. They stage fake
# @opentelemetry packages in a temporary directory, so they need no npm
# registry access and nothing from build/.
.PHONY: nodejs-unit-tests
nodejs-unit-tests:
	node --test packaging/common/nodejs/register.test.js

# Unit tests for sitecustomize.py. They need the `packaging` module (a runtime
# dependency of sitecustomize.py itself); a throwaway virtualenv keeps the
# host Python untouched.
.PHONY: python-unit-tests
python-unit-tests: check-uv-installed
	uv venv --quiet --clear build/python-unit-tests-venv
	uv pip install --quiet --python build/python-unit-tests-venv/bin/python packaging
	build/python-unit-tests-venv/bin/python -m unittest discover \
		--start-directory packaging/common/python --pattern 'test_*.py' --verbose

# Upstream test suites of the vendored pyproto exporter chain
# (packaging/common/python/vendor/), in two throwaway venvs. The vendored
# packages install in editable mode in both, so their modules resolve into the
# vendor source tree (the suites' conftest.py guards check for "pyproto" in
# resolved file paths — which is also why the venv directory names must not
# contain that substring).
#
# - The drop-in venv has no real protobuf-based packages: the pyproto shims own
#   the public opentelemetry.exporter.otlp.proto.* module paths, exactly like
#   in the shipped bundle, and the exporter test suites import through them.
# - The equivalence venv adds the real opentelemetry-proto and proto exporters,
#   which then own the shared public module paths; the equivalence suites
#   compare the pure-Python encoding (private _proto paths) against the real
#   google-protobuf one (public paths).
#
# Test suites are run per package: the tests/ directories share the module
# name "tests" and would collide in a single pytest invocation.
PYPROTO_VENDOR_DIR = packaging/common/python/vendor
PYPROTO_DROPIN_VENV = build/python-vendor-dropin-venv
PYPROTO_EQUIV_VENV = build/python-vendor-equivalence-venv
# The drop-in venv installs the SDK version requirements.txt pins rather than a
# pin maintained here, because the vendored exporters import private SDK and API
# names that only the shipped SDK is guaranteed to carry. A pin of its own goes
# stale silently: the suites keep passing against an SDK the bundle does not
# ship, and an incompatible release reaches the integration tests instead, where
# it surfaces as "0 spans seen" with the ImportError buried in a container log.
# The extras are stripped because the file-configuration extra is the shipped
# bundle's concern, not the exporter test suites'.
PYPROTO_SDK_VERSION = $(shell sed -n \
	's/^opentelemetry-sdk\(\[[^]]*\]\)\{0,1\}==\([^[:space:]]*\)[[:space:]]*$$/\2/p' \
	packaging/common/python/requirements.txt)
.PHONY: pyproto-unit-tests
pyproto-unit-tests: check-uv-installed
	@test -n "$(PYPROTO_SDK_VERSION)" || \
		{ echo "cannot read the opentelemetry-sdk pin from packaging/common/python/requirements.txt"; exit 1; }
	uv venv --quiet --clear --python ">=3.10" $(PYPROTO_DROPIN_VENV)
	uv pip install --quiet --python $(PYPROTO_DROPIN_VENV)/bin/python \
		--requirement packaging/common/python/test-requirements-dropin.txt \
		opentelemetry-sdk==$(PYPROTO_SDK_VERSION)
	uv pip install --quiet --python $(PYPROTO_DROPIN_VENV)/bin/python --no-deps \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-pyproto \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-common \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-http \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-grpc
	set -e; for suite in \
		opentelemetry-exporter-otlp-pyproto-http/tests \
		opentelemetry-exporter-otlp-pyproto-grpc/tests \
		opentelemetry-exporter-otlp-pyproto-grpc/tests_pygrpc; do \
		echo "=== $$suite (drop-in venv) ==="; \
		$(abspath $(PYPROTO_DROPIN_VENV))/bin/python -m pytest -q \
			--rootdir $(PYPROTO_VENDOR_DIR)/$${suite%%/*} \
			$(PYPROTO_VENDOR_DIR)/$$suite; \
	done
	uv venv --quiet --clear --python ">=3.10" $(PYPROTO_EQUIV_VENV)
	uv pip install --quiet --python $(PYPROTO_EQUIV_VENV)/bin/python \
		--requirement packaging/common/python/test-requirements-equivalence.txt \
		opentelemetry-sdk==1.43.0 \
		opentelemetry-proto==1.43.0 \
		opentelemetry-exporter-otlp-proto-http==1.43.0 \
		opentelemetry-exporter-otlp-proto-grpc==1.43.0 \
		protobuf==7.36.2
	uv pip install --quiet --python $(PYPROTO_EQUIV_VENV)/bin/python --no-deps \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-pyproto \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-common \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-http \
		--editable $(PYPROTO_VENDOR_DIR)/opentelemetry-exporter-otlp-pyproto-grpc
	set -e; for suite in \
		opentelemetry-pyproto/tests \
		opentelemetry-exporter-otlp-pyproto-common/tests \
		opentelemetry-exporter-otlp-pyproto-http/equivalence_tests \
		opentelemetry-exporter-otlp-pyproto-grpc/equivalence_tests; do \
		echo "=== $$suite (equivalence venv) ==="; \
		$(abspath $(PYPROTO_EQUIV_VENV))/bin/python -m pytest --benchmark-disable -q \
			--rootdir $(PYPROTO_VENDOR_DIR)/$${suite%%/*} \
			$(PYPROTO_VENDOR_DIR)/$$suite; \
	done

# ============================================================================
# Lint and tooling
# ============================================================================

.PHONY: check-uv-installed
check-uv-installed:
	@if ! uv --version > /dev/null 2>&1; then \
		echo "error: uv is not installed. See https://docs.astral.sh/uv/getting-started/installation/ for installation instructions."; \
		exit 1; \
	fi

.PHONY: check-shellcheck-installed
check-shellcheck-installed:
	@if ! shellcheck --version > /dev/null 2>&1; then \
		echo "error: shellcheck is not installed. See https://github.com/koalaman/shellcheck?tab=readme-ov-file#installing for installation instructions."; \
		exit 1; \
	fi

.PHONY: lint
lint: check-shellcheck-installed
	@echo "Linting shell scripts with shellcheck"
	find . -name '*.sh' -not -path './.git/*' | xargs shellcheck -x
	@echo "Vetting Go code"
	go vet ./...

# ============================================================================
# Clean
# ============================================================================

.PHONY: clean
clean:
	rm -rf build

.PHONY: clean-local-repos
clean-local-repos:
	rm -rf $(LOCAL_REPO_DIR)

# ============================================================================
# Utility
# ============================================================================

.PHONY: list
list:
	@grep '^[^#[:space:]].*:' Makefile
