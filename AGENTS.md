# AGENTS.md

## Project overview

This repository builds Linux system packages (DEB and RPM) for the OpenTelemetry auto-instrumentation suite.
Go code generates one spec and one source archive with the staged payload per component, and the [Open Build Service](https://build.opensuse.org/) (OBS) builds them with debbuild and rpmbuild.
Local builds and CI run the same specs through debbuild and rpmbuild in containers, so every package, test, and image comes from what OBS ships.

## Key commands

```sh
make packages                  # Build all DEB + RPM packages (obs-sources, then debbuild and rpmbuild in containers)
make deb-packages              # Build DEB packages only, into build/deb-rebuild/
make rpm-packages              # Build RPM packages only, into build/rpm-rebuild/
make deb-package-<component>   # Build a single DEB (injector, java, nodejs, dotnet, python, ruby, meta), into build/deb-rebuild-<component>/
make rpm-package-<component>   # Build a single RPM, into build/rpm-rebuild-<component>/
make deb-test-packages         # deb-packages plus the next-version injector and the mock vendor package the E2E tests need
make rpm-test-packages         # Same for RPM

make obs-sources               # Unified spec (debbuild and rpmbuild) + staged source archives for OBS (build/obs-sources/<package>/), each at its upstream version
make obs-sources-<component>   # Same, for one component
make check-reproducible-obs-sources-<component> # Write one component's OBS sources twice and fail unless byte-identical
make deb-rebuild-container     # Build those specs with debbuild the way OBS does
                               #   DEB_REBUILD_IMAGE=ubuntu:24.04 to exercise the Ubuntu dpkg

make go-unit-tests             # Go command unit tests (otel-config-check)
make python-unit-tests         # sitecustomize.py unit tests (throwaway venv, no containers)
make pyproto-unit-tests        # Vendored pyproto exporter test suites (throwaway venvs, no containers)
make integration-test-metadata # Metadata tests over both the debbuild and the rpmbuild output
make integration-test-deb-rebuild   # Metadata tests over the debbuild output
make obs-rpm-rebuild-container # Build the same specs with rpmbuild the way OBS does
                               #   RPM_REBUILD_IMAGE=docker.io/almalinux/9-base to exercise the EL rpm
make integration-test-obs-rpm-rebuild # RPM metadata tests over the rpmbuild output
make integration-tests         # Full E2E tests (requires Podman/Docker, and deb-test-packages and rpm-test-packages first)
make integration-test-deb-java # Single E2E test
make integration-test-deb-lifecycle # Package lifecycle tests (preload, config, install/remove)
make integration-test-rpm-vendor    # Vendor replacement tests (mock acme package)
make integration-test-sitecustomize # sitecustomize.py across Python interpreter versions (2.7–3.x)

make lint                      # shellcheck + go vet
make clean                     # Remove build/
```

## Architecture at a glance

- `cmd/build-spec/obs/` — unified spec and pre-staged source archive per component, built by debbuild and rpmbuild on OBS and locally
- `cmd/package-metadata/` — CI build plans: package images (`-target images`) and OBS uploads (`-target obs`)
- `cmd/obs-publish/` + `packaging/obs/` — OBS API client that commits one package's sources, waits for every build of that revision, and releases it (used by `.github/workflows/obs.yml`)
- `packaging/changes/` — maps changed paths to the components they affect, shared by the image and OBS workflows
- `cmd/otel-config-check/` — declarative-config validator, cross-compiled into the Python package and invoked by sitecustomize.py
- `packaging/builder/` — Go package that describes each component and writes its OBS spec and staged source archive
- `packaging/payload/` — the payload type components return (files, config files, directories, trees, symlinks) and its expansion into the paths staged for OBS
- `packaging/common/` — Config files, POSIX lifecycle scripts, man page templates (referenced by builder)
- `packaging/repo/` — debbuild and rpmbuild scripts that build the specs the way OBS does, and the local APT/YUM test repo generation scripts (all run in containers)
- `packaging/tests/metadata/` — Host-side tests using native Go parsers (no CLI tools)
- `packaging/tests/{java,nodejs,dotnet,python,ruby}/` — Testcontainers-based E2E telemetry tests; `python/` also hosts the sitecustomize.py interpreter compatibility tests (unit tests live next to the script)
- `packaging/tests/lifecycle/` — Package lifecycle tests (preload scripts, config handling, install/remove)
- `packaging/tests/vendor/` — Vendor replacement tests; `mkvendor/` writes the OBS sources of the mock acme package
- `packaging/common/ruby/Gemfile.lock` — Bundler versions and SHA-256 checksums for the Ruby agent and its dependencies
- `packaging/common/<component>/release.txt` — Renovate-managed upstream version pins (Python pins live in `packaging/common/python/requirements.txt`, and the test tooling pins in `packaging/common/python/test-requirements-*.txt`); `meta/release.txt` is the metapackage version, bumped by hand

## Coding conventions

- Packages are built only from the generated spec, by debbuild and rpmbuild.
  The payload is staged in Go into the source archive; the spec only copies it into place.
  Do not add another way to build packages.
- Lifecycle scripts (`packaging/common/scripts/`) must use only POSIX shell builtins — no `grep`, `sed`, or other external commands.
- Metadata tests use `pault.ag/go/debian` and `cavaliergopher/rpm` to parse packages natively. Do not shell out to `dpkg-deb` or `rpm` CLI tools in tests.
- Man pages use section 8 (system administration).
- All config files are `%config(noreplace)` in the spec (`ConfigFile` in `packaging/builder`), so upgrades preserve local edits.
- In configuration files (`.conf`, `.yaml` shipped under `packaging/common/`), use `##` for prose/explanatory comments and `#` for commented-out configuration entries that users can activate by removing the `#` prefix.

## Prose rules

Follow these rules when writing or editing prose in this project.

### Line and paragraph structure
- **One sentence per line** (semantic line breaks).
  Each sentence starts on its own line; do not wrap mid-sentence.
- Separate paragraphs with a single blank line.
- Keep paragraphs between 2 and 5 lines (sentences).

### Section headers

Section headers should be written in sentence case, e.g., "This is an example".

### Links

- Use inline Markdown links: `[visible text](url)`.
- Link the most specific relevant term, not generic phrases like "click here" or "this page."

### Code blocks
- Fence with triple backticks and a language identifier (e.g., ` ```yaml `).
- Use code blocks to provide illustrative examples.
- **One independent command per code block.**
  Do not stack unrelated commands inside the same ` ```bash ` block.
  A reader's "copy" action should never grab more than one thing they intended to run.
  Exceptions: a multi-line invocation continued with `\`, a `key=value` env-var prefix followed by the command (`DASH0_AGENT_MODE=0 dash0 foo`), or a pipeline (`dash0 foo | jq …`) — those are a *single* command.
  Workflows that genuinely involve several steps should use one code block per step, with prose between them describing what the previous step accomplished and what the next one does.

### Punctuation and typography
- End sentences with full stops.
- Use the **Oxford comma** (e.g., "error status, latency thresholds, rate limits, and so on").
- Use curly/typographic quotes in prose (`"..."`, `'...'`); straight quotes are fine inside code blocks.
- Write numbers as digits and spell out "percent" (e.g., "10 percent", not "10%" or "ten percent").

## CONTRIBUTING.md maintenance

CONTRIBUTING.md is the primary onboarding document for new contributors.
Keep it accurate as the codebase evolves:

- **When adding or removing files/directories** referenced in the "Repository Layout" section, update that tree.
- **When adding a new component** (a new language auto-instrumentation package), update the "Adding a New Component" checklist.
- **When changing build commands or Makefile targets**, update the "Building Packages" and "Testing" sections.
- **When adding new prerequisites** (tools, runtimes), update the "Prerequisites" section.
- **When changing how package builds work** (e.g., new download sources, new payload types, new metadata fields), update "How Package Builds Work".
- **When modifying the dependency model** (Provides/Suggests/Recommends/Depends relationships), update both CONTRIBUTING.md and `docs/design/packages-meta-architecture.md`.
- Do not let CONTRIBUTING.md drift from reality — a stale contributor guide is worse than none.

## Design documents

- `docs/design/packages-meta-architecture.md` — Package architecture, dependency model, filesystem layout, interface versioning
- `docs/design/integration-test-plan.md` — Full test matrix
- `docs/design/package-publishing.md` — Building, versioning, signing, and publishing packages on OBS, CI pipeline, blob storage mirror
