# Package building and publishing

## Status

Implemented

## Context

The system packages need to reach users as signed DEB and RPM repositories that `apt` and `dnf` can install from and upgrade against.
As of the beginning of November 2026, the Debian and Ubuntu packages come from [nfpm](https://github.com/goreleaser/nfpm) and never pass through a build service, so nothing signs them or generates repository metadata for them.
The Fedora and EPEL RPMs used to build in [Fedora COPR](https://copr.fedorainfracloud.org/coprs/opentelemetry/opentelemetry-packaging/), which signs them and serves a repository.
COPR, however, only builds RPMs, and it builds every component at once from a release tag.

This document specifies how the packages are built, versioned, signed, and published.

### COPR

[COPR](https://copr.fedorainfracloud.org/coprs/) is a build system for RPM provided by the Fedora project.

### Open Build Service

[OBS](https://build.opensuse.org) is a hosted build farm run by openSUSE.
Like COPR, it builds packages, signs them, and publishes them as repositories.
Unlike COPR, it builds for many distributions, including Debian and Ubuntu, so a single service can cover every target currently in scope for system packages (Debian, Ubuntu, Fedora, and RHEL).

### Release schedule

Packages release at different paces, when the upstream agents (the injector, or the Java, Node.js, .NET, or Python auto-instrumentation) ship.

### Scope

The work is split into phases.

1. **DEBs on OBS.** Build and publish the Debian and Ubuntu packages on the openSUSE Open Build Service (OBS).
   Users install them from the repositories OBS publishes.
2. **RPMs on OBS.** Build the Fedora and EPEL packages on OBS with the same model, from the same spec as the DEBs.
   The repository no longer contains the COPR build: its workflow, its source RPM generator, and the Makefile targets for them are removed.
   Retiring the COPR project and moving users to the OBS repositories happen outside this repository.
   This document covers this phase only in outline.
3. **Blob storage mirror.** Mirror the published repositories to blob storage behind a project domain.
   Cloudflare R2 serves unchanged OBS repositories through `opentelemetry.cdn.cncf.io`, synchronized after successful stable releases.
   Users reach the CDN through `packages.opentelemetry.io`.
4. **Retire GitHub Pages.** Stop publishing the unsigned repositories on GitHub Pages.
   The repository no longer contains their workflow or landing page, and the install instructions point users at `packages.opentelemetry.io`.
   GitHub Pages is turned off, and the `gh-pages` branch is deleted; its last commit is kept as the `gh-pages-archive` tag.
   The nfpm build is removed as well ([#209](https://github.com/open-telemetry/opentelemetry-packaging/issues/209)): every package, in CI, locally, and in the package images, is built from the OBS spec with debbuild or rpmbuild, and no package is attached to a GitHub release any more.

### Goals

- Build the DEB packages, and then the RPMs, on a single hosted build service that signs them and generates repository metadata.
- Release each package independently from the others, when its upstream agent or its packaging changes.
- Keep previously released versions installable.
- Serve the repositories from object storage and a domain the project controls, so the build service can change with limited impact on the users.

### Non-goals

- Running our own build service instance.
- Nightly or development channels.

### Vocabulary

OBS gives common words specific meanings, and this document uses them in the OBS sense.
A **project** (for example `home:opentelemetry:stable`) is a namespace that holds packages, build settings, and a signing key; projects nest with `:`.
An OBS **package** is a directory of source files inside a project, from which OBS builds one or more binary `.deb` or `.rpm` files.
An OBS **repository** is a build target inside a project: a base distribution plus a list of architectures.
When a project publishes, each of its repositories becomes an apt repository that users can add.

A **source commit** stores a new set of files in an OBS package and creates a new **source revision**, much like a Git commit.
OBS then builds that revision for every repository and architecture of the project.
“Git commit” in this document always means a commit in this GitHub repository, and “source revision” always means the OBS one.

## Component versioning

The version of the agents to install is tracked in dedicated files in the GitHub repository, and updated by Renovate.

| Package | Version source |
| --- | --- |
| injector, Java, Node.js, .NET | `packaging/common/<component>/release.txt`, bumped by Renovate |
| Python | the `opentelemetry-distro` pin in `packaging/common/python/requirements.txt`, bumped by Renovate |
| metapackage | `packaging/common/meta/release.txt`, bumped by hand |

## Package versioning

A package version has the form `<component version>-<package release>`.
The component version says which agent the package ships, and the package release says which packaging of that agent it is.

This scheme applies to every package, wherever it is built: OBS, CI, and local builds all build the same spec.
The repository's own release tags version the repository only, and no package is built from them.

The metapackage declares its relations without versions and ships only a README, so it does not change when other packages do.
Its version is bumped by hand when its relations or contents change, for example when a new package joins the suite.
New versions of the `opentelemetry` metapackage are expected to be rare.

## Build process

CI prepares the complete contents of each package from `main` and the recipe to assemble them, and uploads both to OBS.
OBS compiles nothing: it assembles the prepared contents into DEBs with [`debbuild`](https://github.com/debbuild/debbuild), a tool that builds DEBs from an RPM-style spec.
Once every build has succeeded, CI asks OBS to release the package, and OBS copies the binaries into the project users install from.

```mermaid
flowchart TD
    git["Git commit on main"] --> ci["GitHub Actions<br/>prepares the sources of each changed package"]
    ci -- "source commit" --> build["OBS: home:opentelemetry:stable:build<br/>builds every repository and architecture"]
    build -- "release (copies the binaries)" --> stable["OBS: home:opentelemetry:stable<br/>signs, generates repository metadata, publishes"]
    stable -- "GitHub Actions verifies and mirrors" --> mirror["Cloudflare R2<br/>opentelemetry.cdn.cncf.io"]
    users["Users"] --> publicHost["packages.opentelemetry.io"]
    publicHost -- "HTTP 302, same path" --> mirror
```

The mirror copies the published repositories to blob storage on a project domain.
The [install instructions](../../README.md#installing) point users at `packages.opentelemetry.io`.
See [Blob storage mirror](#blob-storage-mirror).

| Concern | Owner |
| --- | --- |
| Choosing what to build, preparing the package contents, generating sources | GitHub Actions, from this repository |
| Building the binary packages | OBS |
| Signing packages and repository metadata | OBS, with a key it generates and holds |
| Generating repository metadata (`Packages`, `Release`, `InRelease`) | OBS |
| Retaining released versions | OBS (`home:opentelemetry:stable`) |
| Serving repositories | Cloudflare R2 behind the project domain, synchronized from OBS |

OBS generates the signing key and keeps it on its signing server, and no private key is ever downloaded, uploaded, or handled by the project.
Subprojects inherit the key of `home:opentelemetry`, and users fetch the public key from the published repository.

## OBS setup

### Packages

Each component is a separate OBS package with its own sources: `opentelemetry-injector`, the 4 `opentelemetry-*-autoinstrumentation` packages, and the `opentelemetry` metapackage.
The packages have no build dependencies on each other, so committing to one rebuilds only that one.
They depend on each other only through unversioned virtual names (see [Linux system packages meta architecture](packages-meta-architecture.md)), so packages at different versions install together.
The `opentelemetry-jmx-scraper` package from that document is not implemented yet; it becomes another OBS package once it is.

### Package release

The package release changes whenever the packaging changes for the same component version, for example its paths, dependencies, or lifecycle scripts.
OBS manages it, so this repository neither stores nor bumps it.

OBS sets the release to `<commits>.<builds>`.
`<commits>` counts the source commits at the current component version, and restarts at 1 when the version changes.
`<builds>` counts rebuilds of the same source revision, which OBS starts on its own, for example after an update to the base distribution.

| Event | Version in the build project | Version users get |
| --- | --- | --- |
| `1.0.0`, first upload | `1.0.0-1.1` | `1.0.0-1.1` |
| Same version, identical sources | stays `1.0.0-1.1`, nothing is committed | `1.0.0-1.1` |
| OBS rebuilds the same source revision | `1.0.0-1.2` | stays `1.0.0-1.1` |
| Same version, packaging changed | `1.0.0-2.1` | `1.0.0-2.1` |
| Next version, `1.1.0` | `1.1.0-1.1` | `1.1.0-1.1` |

A rebuild that OBS starts on its own stays in the build project, because releases happen only when CI requests them.
The next push sees that package's sources as unchanged and skips it.

### Project layout

```text
home:opentelemetry                 owns the signing key; no packages, no repositories
├── :sandbox                       disposable; trying changes before they reach users
└── :stable                        what users install: published, builds disabled, keeps old versions
    └── :build                     CI commits here; a release copies the results into :stable
```

CI commits sources to `home:opentelemetry:stable:build`, which builds them but publishes nothing.
After the builds succeed, CI asks OBS to release the package, and OBS copies its binaries into `home:opentelemetry:stable`.
Each release lands there as a separate entry named `<package>.<timestamp>`, so earlier versions stay in the published repository.

In OBS terms, each repository of the build project has a release target pointing at `home:opentelemetry:stable`, triggered manually, which is what the release request uses.
`home:opentelemetry:stable` is a maintenance release project, the OBS project kind that keeps every release instead of replacing the previous one.
`home:opentelemetry:sandbox` is a separate project for trying changes, and it never releases.

### Credentials

CI authenticates to OBS as a dedicated bot account, with a password held as a repository secret.
OBS scoped tokens can only trigger actions on sources OBS already holds, so they cannot make source commits, which is what this pipeline needs.

The bot is a maintainer of the subprojects only, and not of `home:opentelemetry`, which holds the signing key.
A compromise of the CI credentials reaches the sources and the builds, but not the key.

### Repositories and targets

In phase 1, the stable build project has 2 repositories, both built for the `x86_64` and `aarch64` architectures.

| Repository | Built against | Serves |
| --- | --- | --- |
| `debian` | Debian 12 | Debian 12 and newer |
| `ubuntu` | Ubuntu 22.04 | Ubuntu 22.04 and newer |

The package contents do not depend on the distribution release they are built against, so the packages are expected to install on newer releases of the same distribution.
Debian and Ubuntu get separate repositories in case the content of the packages needs to diverge.

The sandbox has the same repositories as the stable build project, so that a change is tried the way it will be built for users.

### Sources

Nothing is compiled on OBS: its build roots have no network access.
Debian 12 also cannot supply the Go version this repository needs, so a build cannot compile the tools either.

Instead, CI prepares everything a build needs, as Kubernetes does (see [Prior art](#prior-art)).
For each package, `make obs-sources` (or `make obs-sources-<component>`) writes the 2 files that make up its OBS sources.

- `<package>-<version>.tar.gz` holds the prepared package contents for every architecture, a directory per architecture, plus the file lists.
  The packages built in CI and locally, and the package images, come from the same archive, so what is tested is what OBS ships.
- `<package>.spec` is the packaging recipe, rendered from the same component metadata.
  It has no build step: its install step only copies the directory for the build architecture.

OBS builds the spec with `debbuild`.
This keeps a single spec format for DEB and RPM instead of a separate `debian/` tree.

`debbuild` is not part of Debian or Ubuntu, so the build roots take it from `Debian:debbuild` and `Ubuntu:debbuild`, the OBS projects that package it.
Every repository lists the matching debbuild project ahead of the distribution itself, which is what makes OBS choose the `debbuild` recipe for a spec with no `debian/` tree.

### Reproducible sources

The release counter is meaningful only if CI makes source commits when the sources really changed.
CI dates each package by its **source date**: the time of the last Git commit that touched that package's inputs, passed to the generator as [`SOURCE_DATE_EPOCH`](https://reproducible-builds.org/specs/source-date-epoch/).
The archive entries are sorted, owned by root, and dated with the source date, and so are the man pages.
The Python payload carries no `direct_url.json` files, in which pip would record the temporary directory it installed each package from.

An unchanged package regenerates byte-identical sources.
CI compares their file names and MD5 sums with the sources stored on OBS, and skips the upload when they match.
The Build workflow guards this for Python, writing its sources twice with the same source date and failing unless the two are identical.

## Rebuild triggers

CI uploads, rebuilds, and releases a selected package only when the following paths change on a push to `main`, and the generated sources differ from those on OBS:

| Change | Selects |
| --- | --- |
| Anything under `packaging/common/<component>/`, such as a `release.txt` bump | that component |
| Shared packaging code, lifecycle scripts, the tools built into packages, or build configuration | every component |

The tools that plan the work and upload the sources are not inputs, because they change how sources reach OBS, not what is in them.

The typical update trigger is merging a Renovate PR that bumps the pin of a single agent.
Once it merges, only that package is rebuilt, gets the new component version with release `1.1`, and is released.
A builder change selects every package: those whose regenerated sources are unchanged are skipped, and the others get a new release counter at the same component version.

The workflow must also be dispatchable by hand: for the first upload, for a single package, for another Git ref, or to try a change in the sandbox.

## Blob storage mirror

The [mirror workflow](../../.github/workflows/mirror.yml) copies OBS's stable repositories into the Cloudflare R2 bucket `opentelemetry`, served at `https://opentelemetry.cdn.cncf.io`.
The Go tool [`cmd/repo-mirror`](../../cmd/repo-mirror) verifies and copies the original bytes, preserving OBS signatures and relative package paths.
It never handles a private signing key or regenerates repository metadata.

The bucket contains `debian/`, `ubuntu/`, and `rpm/` at its root.
DEB repositories remain flat repositories, and RPM indexes retain their content-addressed names under `rpm/repodata/`.
Requests to `https://packages.opentelemetry.io` receive an HTTP 302 redirect to the same path on `https://opentelemetry.cdn.cncf.io`.
The mirror generates `rpm/opentelemetry.repo` with repository and signing-key URLs on `packages.opentelemetry.io` and enables both `gpgcheck=1` and `repo_gpgcheck=1`.

### Landing pages

The mirror renders `index.html` at the bucket root, with instructions for every repository, and `index.html` at the root of each repository, with instructions for that repository only.
The templates in [`pkg/mirror/site/`](../../pkg/mirror/site) follow the look of opentelemetry.io, but each rendered page is a standalone HTML file with inline styles and no external dependencies.
Commands in the pages use `MIRROR_BASE_URL`, like the generated RPM repo file, so a fork's pages point at its own mirror.

Pages are compared with the bucket on every run and written after the repository metadata, so a page never describes a repository whose metadata is not in the bucket yet.
Like metadata writes, page writes are conditional on the ETag read during planning.
Pages carry `Cache-Control: public, max-age=3600` instead of `no-cache`: they have no consistency requirement with other objects, so caching them for an hour only delays page edits.
A push to `main` that changes the templates or `pkg/mirror/site.go` runs the mirror, so page changes do not wait for a package release.

R2 custom domains do not serve an index document for a directory path.
A URL rewrite rule on the CDN zone therefore serves `index.html` for every path on `opentelemetry.cdn.cncf.io` that ends in `/`, which APT and DNF never request.

### Verification and immutability

The origin is `downloadcontent.opensuse.org`, which serves OBS files directly, with `download.opensuse.org` as a fallback when a request or checksum fails.
The tool verifies DEB `InRelease` and detached `Release` signatures, RPM `repomd.xml` signatures, index checksums, and the size and SHA256 of every new package before making any bucket writes.
It pins the OBS project's primary key fingerprint in the workflow; a new key requires an explicit update to that pin.
Repository fetches restart a bounded number of times when OBS republishes during a fetch.

The current bucket indexes record which packages were uploaded previously.
Entries with the same filename and SHA256 are skipped without requesting the package object; a filename reused with different content fails the run.
New packages use conditional single-part uploads with `If-None-Match: *` and their SHA256 in user metadata.
If an interrupted run already uploaded a package, a `412` response is accepted only when that object's stored SHA256 and size match the verified package.

All new packages across all repositories are uploaded before any metadata changes.
For each changed repository, the tool backs up the current metadata, uploads the key and indexes, and uploads the signed entry point last: `Release`, `Release.gpg`, and then `InRelease` for DEB; `repomd.xml` and then its detached signature for RPM.
The generated RPM repo file follows the signed metadata.
Every metadata write requires the ETag read during planning, or absence if the object was missing, so a conflicting writer stops the run instead of silently replacing its update.

These conditions protect individual objects; a metadata update is not a transaction across multiple objects or repositories.
A failed run can leave partially updated metadata, while its package uploads remain safe to reuse.
Re-running builds a new plan from the bucket's current state and completes the update.
Packages, unlisted package versions, and old content-addressed RPM indexes are never deleted.

### Trigger and recovery

The OBS workflow calls the mirror only after all selected publish jobs succeed and a release to `:stable` was requested.
OBS publishes each repository on its own after a release, and the download server cannot tell a finished publication from one in progress.
The mirror therefore asks the OBS API for the state of every repository and architecture of `home:opentelemetry:stable`, and fetches the origin only once all are published and none is marked dirty.
It waits up to 20 minutes, and fails without bucket writes if OBS is still publishing when the window ends; a release that changed nothing finds the repositories published at once and succeeds without writes.
OBS can take a moment to mark a repository dirty after a release, so a run that starts in that moment mirrors the previous state, and the next run mirrors the rest.

Manual dispatch covers direct OBS releases, project configuration changes, key renewals, and recovery.
It defaults to a dry run; calls from the OBS workflow default to publishing.
A repository-wide concurrency group serializes both invocation paths, with metadata conditions also detecting writers outside that group.
The [release runbook](../../RELEASING.md#mirroring-to-r2) describes configuration, dry runs, and rollback.

### Metadata backups and caching

Before replacing a changed repository's metadata, the mirror saves its previous metadata under `_snapshots/<UTC timestamp>/<repository>/`.
Only a mutually consistent, signature-verified previous set becomes a rollback snapshot; an interrupted live update is repaired without replacing earlier valid backups.
A `_complete` object written last identifies a finished backup, and the 10 newest complete snapshots per repository are retained after successful publication.
Incomplete backups do not count toward retention and are pruned once they are a day old; deletions are restricted to `_snapshots/`.

The bucket administrator configures edge caching for `.deb` and `.rpm` files, which are immutable, for 30 days.
The mirror writes live metadata with `Cache-Control: no-cache`, so the CDN revalidates it on every request instead of applying its default caching by file extension.
Without that header, Cloudflare cached `Packages.gz` for 4 hours while `InRelease` was served fresh, and `apt update` failed with a size mismatch until the cached index expired.
Flat DEB repositories have no signed `by-hash` support, and RPM metadata and detached signatures are separate objects, so a client that downloads them during a sync can still see a mix of old and new metadata.
Retrying after the sync completes resolves that.
The tool requires no Cloudflare cache-purge token, but metadata written before it set the header keeps the CDN's default caching until it next changes or is purged.

Changing build services or rotating the signing key still requires users to update their trusted key, as described in [Risks](#the-signing-key-cannot-be-ported-to-a-different-build-service).
The mirror keeps the repository address independent of that choice.

## Risks

### The signing key cannot be ported to a different build service

OBS generates the signing key and keeps it on its signing server, and the project cannot export it.
Everything users install is signed by a key that belongs to the build service rather than to the project.
If the project leaves OBS, or OBS rotates or retires the key, the packages and the repository metadata are signed by a different key.
That costs every user a manual step: an installed system has to trust the new signing key before it can install or upgrade the packages again.

The mirror bounds that step to the key alone.
Users are instructed to point their package managers at the project domain, so a change of build service does not also make them change the repository address they configured.

### The build root depends on outside projects

`debbuild` reaches the build roots from `Debian:debbuild` and `Ubuntu:debbuild`, at whatever version those projects publish at the time of the build.
They are maintained outside this project: a break in them, or an end to their support for a Debian or Ubuntu release, stops the pipeline until it is worked around.
The fallback is the `debian/` tree that [Alternatives considered](#a-native-debian-directory) rejects, which is a larger change than the situation would warrant.

## Prior art

The design follows how Kubernetes publishes its packages ([KEP-1731](https://github.com/kubernetes/enhancements/tree/master/keps/sig-release/1731-publishing-packages), implemented in [kubernetes/release](https://github.com/kubernetes/release)).
Kubernetes builds and signs its DEBs and RPMs on OBS, from prebuilt binaries its release pipeline produces.
CI commits a spec and a tarball per package to a build project, waits for the builds, and releases the result into a publishing project.
Users install through a vanity domain (`pkgs.k8s.io`), so the storage behind it can change.

We take the same model, with 2 differences.
We ship a single product line, so there is a single pair of build and publishing projects instead of a pair per minor version.
Each package is versioned by the agent it bundles, not by a shared release version.

## Alternatives considered

### A native `debian/` directory

Generate a `debian/` tree (`control`, `rules`, maintainer scripts) next to the RPM spec.
Rejected because it is a second metadata projection in a different format to keep in sync, while `debbuild` builds DEBs from the spec format the RPM path already uses.
The cost of that choice is the dependency on `Debian:debbuild` and `Ubuntu:debbuild` described in [Sources](#sources), which a `debian/` tree would not need.

### Building on OBS from source

Run `go build` and fetch the upstream agents during the OBS build, as the COPR build did.
Rejected because OBS build roots have no network access.
The required Go version is also unavailable in the standard Debian 12 repositories, and the other distributions need backports or additional repositories to provide it.
Preparing the contents in CI removes every build dependency, so Debian and Ubuntu can share a single spec.

### Releasing every package together from a release tag

Build and release all packages from a single tag, as the COPR build did.
Rejected because it couples the release of every agent to every other, rebuilds unchanged packages, and forces a shared version that does not tell users which agent a package contains.

### Using `osc` in CI

Run `osc` in CI, as Kubernetes does.
Rejected because `osc` is not on PyPI and needs the system `rpm` Python bindings, so a GitHub runner would need an openSUSE container just to run it.
It would also need the password written to its configuration file on the runner, and `osc results --watch` can report the previous revision as built right after a commit.
