# Contributing to OpenTelemetry Packaging

## Prerequisites

- **GNU Make 4.0+** (the Makefile uses constructs that GNU Make 3.81 cannot parse)
- **Go 1.26+** (writes the OBS sources and runs the tests; `.go-version` holds the toolchain CI builds the OBS sources with, which `goenv`, `mise`, and `actions/setup-go` all read)
- **git** (needed by the package-image metadata unit tests, which construct git histories to exercise build-plan selection)
- **npm** (needed to fetch the Node.js auto-instrumentation agent from the npm registry)
- **Python 3 with pip** (needed to fetch the Python auto-instrumentation packages; invoked as `python3 -m pip`)
- **[uv](https://docs.astral.sh/uv/)** (needed by the Python test targets, which build their virtualenvs with it; `make python-unit-tests` and `make pyproto-unit-tests` stop with an installation hint if it is missing)
- **A container engine** (Podman or Docker, needed to build packages, which debbuild and rpmbuild do in containers, and for package images, local repository generation, and integration tests).
- **CPU emulation for other architectures** (only to build for an `ARCH` other than the host's: the rebuild containers run on the target platform, so the engine needs QEMU registered with binfmt_misc; see "Building packages").

No Ruby, FPM, or special Docker images are required to build packages: the rebuild containers use stock Debian, Ubuntu, Fedora, and AlmaLinux images.

macOS ships GNU Make 3.81 as `make`, which fails on this Makefile with `*** unterminated call to function 'shell': missing ')'`.
Install a current GNU Make with Homebrew and run the targets through `gmake`:

```sh
brew install make
```

Every `make` invocation in this document is then `gmake` instead.

## Repository layout

```
cmd/build-spec/obs/          CLI entry point for writing the specs and source archives that OBS, and the local builds, build
cmd/package-metadata/        Per-component package metadata and build plans for CI (package images, OBS)
cmd/obs-publish/             CLI entry point for uploading, building, and releasing one package on OBS
cmd/repo-mirror/             CLI entry point for verifying and mirroring the signed OBS repositories to R2
cmd/otel-config-check/       Declarative-config validator shipped inside the Python package
pkg/mirror/                 Signed repository verification, sync planning, conditional R2 publishing, and metadata backups (see its README)
  site/                     Templates of the landing pages served at packages.opentelemetry.io
packaging/
  builder/                   Go library that describes the packages and writes their OBS sources
    builder.go               Component and Config types, common metadata
    components.go            Per-component definitions (injector, java, nodejs, dotnet, python, ruby, meta)
    download.go              Upstream artifact download helpers
    ruby.go                  Ruby gem selection, verification, and extraction
    obsspec.go               Unified debbuild and rpmbuild spec generation for the OBS build, one spec per component
    obssources.go            OBS source archives: the payload staged for every architecture
    stage.go                 Payload staging into a buildroot, with generated %files lists
  common/                    Shared assets referenced by the builder
    <lang>/otel-config.yaml   Language-specific declarative configuration file, shipped by that language package (valid as shipped)
    scripts/                 POSIX lifecycle scripts (postinstall, preuninstall)
    injector/                Config files, man page template, README, release.txt (version pin)
    java/                    "
    nodejs/                  " (plus register.js, the --require entry point with declarative-config support, and its unit tests)
    dotnet/                  "
    python/                  Config, man page template, README, requirements.txt (bundle version pins), test-requirements-*.txt (pyproto test tooling pins, kept out of vendor/ so Renovate sees them), sitecustomize.py (plus its unit tests)
      vendor/                The pyproto exporter chain, developed here with its test suites (unpublished pure-Python packages; see its README)
    ruby/                    Ruby entry point, configuration, man page template, README, Gemfile, and Gemfile.lock
    meta/                    release.txt: the metapackage's own version, bumped by hand (not Renovate-managed)
  changes/                   Selects the components a set of changed paths affects, for CI
  images/                    Package-image tooling
    config.json              Supported packages and architectures
    Dockerfile               Shared package extraction and image definition
  obs/                       Minimal OBS API client in place of osc: commit sources, wait for the builds, release (see its README)
  payload/                   Package payload description and its expansion into the paths to stage
  repo/                      debbuild and rpmbuild scripts that build the specs the way OBS does, and the local test repository generation scripts
  tests/                     Integration tests
    metadata/                       Host-side metadata validation of the debbuild and rpmbuild output
    images/                         Package-image contents and copy tests
    pyprotogrpc/                    Pure-Python gRPC transport tests against the otel-sink (host-side)
    {python,java,nodejs,dotnet,ruby}/    Matrix E2E tests (deb+rpm × base images) asserting via the otel-sink
                                    (python/ also hosts the sitecustomize.py interpreter compatibility tests)
    lifecycle/                      Package lifecycle tests (preload scripts, config handling, install/remove scenarios)
    vendor/                         Vendor replacement tests (plus mkvendor/, which writes the mock acme package's OBS sources)
    shared/                         Shared test application sources
testutil/                    Shared Go test helpers
  otelsink/                  In-process OTLP sink + typed assertion API for E2E tests
docs/design/                 Architecture and design documents
```

## How package builds work

Packages are built in two steps, the same on the Open Build Service (OBS), in CI, and locally.
`cmd/build-spec/obs` writes, for each component, a spec and a source archive holding the staged payload for every architecture.
debbuild and rpmbuild then build that spec: on OBS for the published repositories, and in containers (`make deb-packages`, `make rpm-packages`) for local builds, tests, and package images.
OBS builds have no network access, so everything below happens while the sources are written, and the spec only copies the staged payload into place.

`cmd/build-spec/obs`:

1. **Downloads upstream artifacts** from their respective release channels:
   - `libotelinject.so` from [opentelemetry-injector](https://github.com/open-telemetry/opentelemetry-injector) GitHub Releases
   - Java agent JAR from [opentelemetry-java-instrumentation](https://github.com/open-telemetry/opentelemetry-java-instrumentation) GitHub Releases
   - Node.js agent from npm (`@opentelemetry/auto-instrumentations-node`)
   - .NET agent from [opentelemetry-dotnet-instrumentation](https://github.com/open-telemetry/opentelemetry-dotnet-instrumentation) GitHub Releases (glibc only; musl-based distributions use apk, which this project does not build)
   - Ruby gems from RubyGems with SHA-256 checksums from `packaging/common/ruby/Gemfile.lock`, including the native `google-protobuf` gem for the target architecture
   - Python packages via `pip`, as defined by `packaging/common/python/requirements.txt`

   The Python package bundles compiled C extensions, so its wheels are fetched
   for a fixed target architecture and for the interpreters listed in
   `supportedPythonVersions` (`download.go`) rather than for the build host.
   PyPI requirements are installed
   binary-only (manylinux wheels for the target arch); unpublished pure-Python
   requirements — the pyproto exporter chain developed under
   `packaging/common/python/vendor/` (see its README for provenance) — are built
   from source in a second pass and merged in. This keeps the produced package
   correct regardless of the build host's OS, architecture, or Python version.

   The resolution is run once per supported interpreter, and the results are then partitioned.
   Anything every interpreter resolved to the same file is installed once into the bundle root: the pure-Python wheels, and the stable-ABI wheels such as the `abi3` one `psutil` publishes.
   Everything else goes into a per-interpreter subdirectory named after that interpreter's CPython ABI tag (`cp310`, `cp311`, and so on).
   Each subdirectory carries its own `all-dependencies.txt` manifest, because a distribution can resolve to a different version on each interpreter, as `rpds-py` does on 3.10, and a single shared manifest would misreport what the process actually loads.
   At run time `sitecustomize.py` puts the subdirectory matching the running interpreter on `sys.path`, directly after the bundle root.

   `sitecustomize.py` therefore has to know which interpreters the bundle actually carries, and it does not derive that from a minimum version.
   The compiled extensions are each built against a single CPython ABI, and `rpds-py` has no pure-Python fallback, so an interpreter newer than every one in the bundle has no working copy of it there.
   The builder writes the set it resolved into the script by replacing the `_SUPPORTED_PYTHON_MINORS` line marked with the `supported-python-minors` comment, and the script's version gate is a membership test against that set.
   Change `supportedPythonVersions` and the gate follows; never edit that line by hand.

2. **Stages the payload** for every architecture into the source archive (`stage.go`, `obssources.go`): files, config files, directories, trees, and symbolic links, as `packaging/payload` expands them, with a file list for each package format beside each tree.

3. **Writes the spec** (`obsspec.go`, `opentelemetry.spec.tmpl`) with the component's metadata:
   - `Provides` virtual package names (e.g., `opentelemetry-injector1`)
   - `Suggests` for soft dependencies between language packages and the injector
   - `Recommends` for the metapackage's language package references
   - Lifecycle scriptlets, config files (`%config(noreplace)`), man pages, and documentation

### Where package metadata lives

Each component in `components.go` declares its identity and lifecycle metadata as fields, with `Provides`, `Requires`, `Recommends`, and `Suggests` grouped under `Relations`, separately from the `ContentsFunc` that stages its payload.
That separation has one purpose: the metadata alone is enough to generate an RPM spec, so `obsspec.go` can render one without downloading a single upstream artifact.

Add or change a package relationship in `components.go` and nothing else.
rpmbuild and debbuild read it from there, through the specs generated from it.

### Dependencies rpmbuild adds

An RPM built by rpmbuild also gets dependencies generated automatically from the payload.
The Node.js package gains `Requires: /usr/bin/node`, the Python package `Requires: /usr/bin/python3`, and the .NET, Python, and Ruby packages pick up the glibc symbol versions their bundled binaries need.
Those requirements are kept, since they are real constraints on where a package can install.

The matching `Provides` are not.
The spec sets `__provides_exclude_from` for `/usr/lib/opentelemetry`, so the bundled libraries never advertise their SONAMEs as system-wide providers.
The injector is preloaded by absolute path and is never resolved by SONAME, so publishing `libinjector.so()(64bit)` would only risk satisfying an unrelated package's dependency.

### Building DEBs and RPMs on the Open Build Service

DEBs and RPMs have a second producer too, used by the [Open Build Service](https://build.opensuse.org/) (OBS), which builds, signs, and publishes the repositories.
One spec per component serves both: OBS builds it with debbuild for the Debian and Ubuntu repositories, and with rpmbuild for the Fedora and EL ones.
OBS builds have no network access, and the Debian releases do not ship the Go version `go.mod` asks for, so nothing is compiled or downloaded there.
The payload is staged beforehand, by the same builder as every other path, and committed to OBS in the source archive.

Each component is its own OBS package, so a component can be built and released on its own.
Each is versioned by the upstream agent it ships, the version in its pin (see "Upstream version pins"), not by the packaging tag.
Write the sources of every component:

```sh
make obs-sources
```

Or of a single one:

```sh
make obs-sources-injector
```

Both write `build/obs-sources/<package>/`, the content of the OBS package of the same name, by running:

```sh
go run ./cmd/build-spec/obs -output build/obs-sources
```

`-version` overrides every component's version, for testing.

Each directory holds two files.
`<package>.spec` is a spec rendered from `components.go`, with nothing to build.
`<package>-<version>.tar.gz` holds the payload staged for each architecture, named by its DEB architecture, under `<arch>/root`, or once under `all/root` for an architecture-independent component.
Beside each tree are two file lists, `<component>.deb.files` and `<component>.rpm.files`: the RPM one carries `%attr` and the `%config(noreplace)` qualifiers rpmbuild needs, the DEB one does neither.
The spec picks the tree and the list for the architecture and the builder it runs under, and copies the tree into the buildroot.
The few differences between the two builders sit under `%if "%{_vendor}" == "debbuild"`; everything else, including the lifecycle scriptlets, is shared.
The archive entries, and the date in the man pages, carry the time in [`SOURCE_DATE_EPOCH`](https://reproducible-builds.org/specs/source-date-epoch/), so identical payloads give identical archives and an unchanged component is no change to commit.
Without it the archive records the current time, and the command warns.
The Python payload is the one pip writes, and pip records in every `*.dist-info/direct_url.json` the URL it installed the package from, a temporary directory that changes at every run.
The builder deletes those files, which [PEP 610](https://peps.python.org/pep-0610/) makes optional, and drops their rows from each `RECORD`.
The `otel-config-check` binary the Python payload bundles is the only compiled part of an archive, and it is built with `-buildvcs=false`: a binary stamped with the commit it was built from would make that archive differ at every commit, whatever its inputs did.
Which compiler builds it is an input too, so the [Build on OBS workflow](.github/workflows/obs.yml) pins the toolchain to `.go-version` and runs with `GOTOOLCHAIN=local`, rather than taking whatever the runner image ships that week.
Renovate bumps that pin on its own, in a PR of its own: the next upload then rebuilds and releases every package, which is why it is not grouped with the other dependency updates.

To check that a component's sources are reproducible, write them twice with the same `SOURCE_DATE_EPOCH` and compare the two, which CI does for Python:

```sh
make check-reproducible-obs-sources-python
```

Some properties of the DEBs are worth knowing:

- The DEB version is the upstream version with a semver pre-release after a tilde (`1.0.0~rc.1` for `1.0.0-rc.1`), followed by a revision that OBS sets from its own commit and build counters (`-2.1`).
  A packaging-only change keeps the version and gets a higher revision, so it still upgrades.
- The spec sets `AutoReq: no` for debbuild, so the dependencies are exactly those in `components.go`.
- The file lists declare no `%attr`: debbuild would turn each one into a `chown` and `chmod` in the `postinst`. The modes come from the source archive instead, and the spec sets umask 022 for the directories and man pages debbuild creates itself.
- debbuild writes no `md5sums` control file. dpkg generates the equivalent at unpack time, so `dpkg --verify` and `debsums` work on an installed package either way; what remains is the advisory lintian `no-md5sums-control-file` tag.
- The compression follows the build distribution's `dpkg` default: xz on Debian, zstd on Ubuntu.
- The packages are not byte-reproducible: debbuild stamps the directories it creates, and the man page it recompresses, with the time of the build. The source archives are, which is what matters for OBS, where a changed archive is a rebuild.

Nothing is compiled or downloaded at build time.
The spec has no `BuildRequires`, because the payload is staged beforehand.
The spec sets globals for rpm: no debuginfo, no stripping of the prebuilt binaries, and no private libraries published as `Provides`.
`AutoReq` stays on for rpm, so the glibc symbol versions the binaries need remain install constraints.

### Building the sources locally

`make deb-rebuild-container` builds every generated spec with debbuild in a container, the way OBS does, and `make integration-test-deb-rebuild` runs the metadata tests over the result:

```sh
make integration-test-deb-rebuild
```

`DEB_REBUILD_IMAGE` selects the build distribution, `debian:12` by default; CI runs it against `ubuntu:24.04` as well.
`DEBBUILD_VERSION` pins debbuild itself, which is built from its release tarball because the project publishes no package of its own.
Keep it pinned: the specs set `%global __mkdir_p` and `%global __gzip`, macros internal to debbuild, and an upstream rename should fail on the commit that moves the pin rather than on an unrelated one.

That is also why the rebuild is worth running at all.
Every other assertion about this path reads the text of the generated spec, and a spec that is wrong in a way debbuild agrees with passes all of them.

`make obs-rpm-rebuild-container` builds the same specs with rpmbuild, and `make integration-test-obs-rpm-rebuild` runs the RPM metadata tests over the result:

```sh
make integration-test-obs-rpm-rebuild RPM_REBUILD_IMAGE=docker.io/almalinux/9-base
```

`RPM_REBUILD_IMAGE` defaults to Fedora 44.
The EL 9 image exercises the oldest rpm, 4.16, which has to parse the spec too.

To run debbuild by hand instead, create the `_topdir` skeleton first:

```sh
mkdir -p "$PWD"/top/{BUILD,BUILDROOT,DEBS,SDEBS,SOURCES,SPECS}
```

debbuild creates none of those itself, and without them fails with only `Exec of /var/tmp/deb-tmp.prep.NNN failed (%prep): 512` to go on.
That is the general shape of a debbuild failure: it discards the output of every section it runs unless given `-vv`, so the exit status is all that reaches the log.
Reach for `-vv` first when a build fails for no stated reason.

```sh
debbuild --define "_sourcedir $PWD" --define "_topdir $PWD/top" -bb <package>.spec
```

An OBS repository builds with debbuild when its first path is the debbuild project for that release, for example `Debian:debbuild/Debian_12` before `Debian:12/standard`.
That project's configuration sets `BuildEngine: debbuild`; it has to come first because some base projects, such as `Debian:13`, reset everything configured before them.

To check the result, download the binaries with `osc getbinaries` and point the metadata tests at them:

```sh
PACKAGES_DIR=<dir> go test -run TestDeb ./packaging/tests/metadata/
```

### Upstream version pins

Most components pin their upstream artifact in `packaging/common/<component>/release.txt`.
Python uses `packaging/common/python/requirements.txt`, and Ruby uses `packaging/common/ruby/Gemfile.lock`.
For example, the Java pin looks like this.

```
# renovate: datasource=github-releases depName=open-telemetry/opentelemetry-java-instrumentation
v2.16.0
```

[Renovate](https://docs.renovatebot.com/) automatically opens PRs when upstream releases are published.
The metapackage ships no upstream artifact, so `packaging/common/meta/release.txt` has no `# renovate:` annotation and Renovate leaves it alone.
Bump it by hand when the metapackage's own relations or contents change, not when a package it pulls in is updated.

When updating the Ruby gems, edit `packaging/common/ruby/Gemfile` and regenerate the lockfile in that directory with Bundler 4.
Keep both Linux GNU platforms and their checksums in the lockfile.
The builder reads the package version from the resolved `opentelemetry-auto-instrumentation` gem.

```sh
bundle lock --add-platform aarch64-linux-gnu x86_64-linux-gnu --add-checksums
```

## Building packages

Build all packages (DEB + RPM) for amd64:

```sh
make packages
```

Build a single format:

```sh
make deb-packages
```

```sh
make rpm-packages
```

Build a single component, for example the injector DEB or the Java RPM:

```sh
make deb-package-injector
```

```sh
make rpm-package-java
```

Specify the architecture:

```sh
make packages ARCH=arm64
```

debbuild and rpmbuild run in a container for the target platform, so building for an architecture other than the host's runs that container under emulation.
Docker Desktop, Colima, and Podman machines register QEMU for this out of the box.
On a Linux host, register it once, for example with the `tonistiigi/binfmt` image; without it the build fails with `exec format error`:

```sh
docker run --privileged --rm tonistiigi/binfmt --install all
```

Each package takes the version of the upstream agent it ships, from its version pin (see "Upstream version pins").
`make packages` writes the OBS sources (`make obs-sources`) and then builds them with `make deb-rebuild-container` and `make obs-rpm-rebuild-container`.
The DEBs land in `build/deb-rebuild/` and the RPMs in `build/rpm-rebuild/`; a single component goes to `build/deb-rebuild-<component>/` or `build/rpm-rebuild-<component>/`, so it leaves the full build alone.
`DEB_REBUILD_IMAGE` and `RPM_REBUILD_IMAGE` select the build distribution, as described in "Building the sources locally".

The Python package ships the `otel-config-check` validator, which the make targets cross-compile for every architecture beforehand (`make otel-config-check-all`, producing `build/bin/otel-config-check-<arch>`).
When invoking `cmd/build-spec/obs` directly for the Python component, build those binaries first, or point `-config-check-dir` at them.

### Building package images

Build all configured package images:

```sh
make images
```

See [the image documentation](packaging/images/README.md) for configuration, image contents, naming, and individual Make tasks.

## Testing

### Go command unit tests (fast, no containers)

Unit tests cover the Go commands, the package builder, the payload expansion, package-image configuration, build-plan selection, the OBS client, repository metadata verification, and mirror sync planning.

```sh
make go-unit-tests
```

### Node.js register.js unit tests (fast, no containers)

Unit tests for the routing logic in `packaging/common/nodejs/register.js` (the declarative-configuration branch, the degrade-to-a-warning behavior, and the resolution of the upstream entry points through the published `exports` map).
They stage fake `@opentelemetry` packages in a temporary directory and load `register.js` with `node --require`, so they need neither npm registry access nor a built package.

```sh
make nodejs-unit-tests
```

### Python sitecustomize unit tests (fast, no containers)

Unit tests for the guard logic in `packaging/common/python/sitecustomize.py` (version gate, protocol and configuration-file checks, double-instrumentation detection, dependency-conflict checking).
They run in a throwaway virtualenv under `build/`, so the host Python is untouched.

```sh
make python-unit-tests
```

### Pyproto exporter tests (fast, no containers)

The test suites of the pyproto packages developed under `packaging/common/python/vendor/`.
They run in two throwaway virtualenvs under `build/`: a drop-in venv where the pyproto shims own the public `opentelemetry.exporter.otlp.proto.*` module paths (like in the shipped bundle), and an equivalence venv where the real protobuf-based packages own those paths and the suites compare the pure-Python encoding against the real `google-protobuf` one.
See [the vendor README](packaging/common/python/vendor/README.md) for the details.

```sh
make pyproto-unit-tests
```

### Pure-Python gRPC transport tests (fast, no containers)

Transport-level tests for the grpcio-free gRPC client (`_pygrpc`) of the pyproto OTLP/gRPC exporter, run against `testutil/otelsink` — which serves OTLP through grpc-go, the same server stack as the Collector's OTLP receiver.
The suite runs against the vendored package by default; `PYGRPC_SRC_DIR` overrides the source tree (e.g. a fork checkout).

```sh
make pyproto-grpc-integration-tests
```

### Python sitecustomize interpreter compatibility tests (containers required)

The injector cannot know which Python version a process runs, so `sitecustomize.py` must parse and self-deactivate gracefully on unsupported interpreters (down to Python 2.7) and pass its version gate on supported ones.
These tests execute an unmodified application under real interpreters (`python:2.7` through `python:3.13` images) with `sitecustomize.py` on `PYTHONPATH` and assert the application always runs to completion.

```sh
make integration-test-sitecustomize
```

### Metadata tests (containers required)

Validate that built packages declare correct `Provides`, `Depends`, `Suggests`, `Recommends`, and contain the expected files.
These tests parse `.deb` and `.rpm` files natively in Go using [pault.ag/go/debian](https://pkg.go.dev/pault.ag/go/debian/deb) and [cavaliergopher/rpm](https://pkg.go.dev/github.com/cavaliergopher/rpm) — no `dpkg-deb` or `rpm` CLI tools needed.
The tests themselves run on the host, but the packages they check are built with debbuild and rpmbuild in containers.

```sh
make integration-test-metadata
```

It builds both formats and runs the tests over each; `PACKAGES_DIR` points them at any other directory of packages, and they skip when it is unset.

### Package-image tests (containers required)

Build and test all configured package images:

```sh
make integration-test-images
```

These tests are also included in `make integration-tests`.
See [the image Make tasks](packaging/images/README.md#make-tasks) for per-component targets.

### Integration tests (containers required)

End-to-end tests install packages in Debian/Fedora containers from a local APT/YUM repository, start instrumented applications, and verify telemetry output.
The aggregate target also builds and tests package images.

The tests install the packages the rebuild targets wrote, so build them first, together with the next-version injector and the mock vendor package the lifecycle and vendor tests need:

```sh
make deb-test-packages
```

```sh
make rpm-test-packages
```

Then run all integration tests (they create the local repositories and build the package images first):

```sh
make integration-tests
```

A test target whose packages are missing stops and names the target that builds them.
It does not build them itself, so that CI, which downloads the packages from the rebuild jobs, does not build them again.
It also stops when the packages were built for an architecture other than `ARCH`, or when a file they are built from changed after they were built.
Set `PREBUILT_PACKAGES=1` to install them anyway; CI sets it, because the age of a downloaded package says nothing about what it was built from.

Run a specific format and language combination:

```sh
make integration-test-deb-java
```

```sh
make integration-test-rpm-nodejs
```

```sh
make integration-test-deb-python
```

To check Ruby instrumentation, declarative configuration, and startup on an unsupported interpreter, run the Ruby DEB tests.

```sh
make integration-test-deb-ruby
```

The DEB targets also run the per-language declarative-configuration scenarios (`Test<Lang>DeclarativeConfiguration`), which point `OTEL_CONFIG_FILE` at the shipped `otel-config.yaml` and assert telemetry end to end.

### Lifecycle and vendor tests (containers required)

The lifecycle tests validate the injector's `/etc/ld.so.preload` scripts, config file handling across remove, purge, and upgrade, and install/remove dependency scenarios.
The vendor tests validate the vendor replacement mechanism using a mock `acme-java-autoinstrumentation` package, whose OBS sources `packaging/tests/vendor/mkvendor` writes with the same `packaging/builder` API a vendor uses.

```sh
make integration-test-deb-lifecycle
```

```sh
make integration-test-rpm-vendor
```

The upgrade scenarios install from a second local repository (`build/local-repo/{apt,rpm}-next`) serving an injector built at `NEXT_VERSION` (defaults to the injector's version pin followed by `.1`) with a modified `default_env.conf`; `make deb-next-package` and `make rpm-next-package` build it.
The vendor scenarios install from a third local repository (`build/local-repo/{apt,rpm}-vendor`) so the E2E suites never see two providers of the same virtual package; `make deb-vendor-package` and `make rpm-vendor-package` build it.
The Makefile creates the local repositories as target prerequisites, from those packages.

The Python integration tests run on the architecture of the containers your engine starts.
The package is architecture-specific, so build it for that architecture — for example, on an arm64 host:

```sh
make ARCH=arm64 rpm-test-packages
```

```sh
make ARCH=arm64 integration-test-rpm-python
```

The Python tests activate the agent through the injector: the package's conf.d drop-in sets `python_auto_instrumentation_agent_path_prefix`, and the injector prepends the agent's `glibc/` directory to `PYTHONPATH` for Python processes.

### Linting

```sh
make lint
```

This runs `shellcheck` on all shell scripts and `go vet` on all Go code.

## Package architecture

See [docs/design/packages-meta-architecture.md](docs/design/packages-meta-architecture.md) for the full design, including:

- The package structure and virtual package dependency model
- `Provides`/`Suggests`/`Recommends` relationships
- Filesystem layout (`/usr/lib/opentelemetry/`, `/etc/opentelemetry/`)
- Interface versioning for vendor package compatibility
- Lifecycle scripts for `/etc/ld.so.preload` management
- `opentelemetry-jmx-scraper`, a standalone package outside the dependency graph (its own filesystem prefix, no injector/metapackage relationship)

## Adding a new component

To add a new language auto-instrumentation package:

1. Create config files in `packaging/common/<lang>/` (injector.conf, man page template, and README).
   Add a language-specific declarative configuration file `packaging/common/<lang>/otel-config.yaml`, shipped at `/etc/opentelemetry/<lang>/otel-config.yaml`.
2. Pin the upstream version in `packaging/common/<lang>/release.txt` or teach `builder.UpstreamVersion` to read the language lockfile.
3. Add a download function in `packaging/builder/`.
4. Add a component definition in `packaging/builder/components.go` following the pattern of `Java`.
5. Register the component in `AllComponents`, the Makefile, and the OBS build plan tests.
   When adding a recommendation to `Meta`, bump `packaging/common/meta/release.txt`.
6. Add metadata tests in `packaging/tests/metadata/metadata_test.go`.
7. Add a matrix integration test in `packaging/tests/<lang>/`: one `<lang>_test.go` with a `{deb, rpm} × base image` matrix, plus `Dockerfile.deb` and `Dockerfile.rpm` parameterized by `BASE_IMAGE`. Assert on the exported telemetry via `testutil/otelsink`.
8. Add the language to the `languages` list in `packaging/tests/lifecycle/lifecycle_test.go`, so the install scenarios cover it.
9. Add the language to the `lang` matrix in `.github/workflows/build.yml` and the configuration tests in `cmd/otel-config-check/`.
10. Add the package to `siteLanguages` in `pkg/mirror/site.go` and the installation examples in the README.

## Releasing

System-package releases and automatic package-image publication are documented separately in [RELEASING.md](RELEASING.md).
Package images follow merged upstream version pins and do not require a system-package release.
