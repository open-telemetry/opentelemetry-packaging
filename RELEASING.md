# Cutting a release

A release is cut by pushing a version tag to the `open-telemetry/opentelemetry-packaging` repository.

```sh
git tag v1.0.0
```

```sh
git push origin v1.0.0
```

The tag push triggers the [Build workflow](.github/workflows/build.yml), which lints, runs the unit and compatibility tests, builds the DEB and RPM packages for `amd64` and `arm64` with the version taken from the tag, and runs the full integration test matrix against the built packages.
When all tests pass, the `publish-release` job creates a GitHub release with auto-generated notes and all `.deb` and `.rpm` files attached.
The `publish-release` job runs only in the `open-telemetry/opentelemetry-packaging` repository: tags pushed to forks build and test, but do not create a release.

Publishing the release triggers the [Publish Package Repositories workflow](.github/workflows/publish-repos.yml), which:

1. Downloads the `.deb` and `.rpm` assets from the release.
2. Generates the APT repository metadata in a Debian container, and the YUM repository metadata (with `createrepo_c`, to preserve weak dependencies) in a Fedora container.
3. Renders the landing page from `packaging/repo/index.html`, substituting the release tag and the repository URL.
4. Deploys the result to the `gh-pages` branch.

The workflow can also be dispatched manually with an existing release tag, to re-publish the repositories without cutting a new release.

```sh
gh workflow run publish-repos.yml -f tag=v1.0.0
```

## Package images

Package images have a separate release flow and do not wait for a packaging release tag or published DEBs.
The [Package images workflow](.github/workflows/images.yml) builds, tests, and publishes an affected component when its Renovate-managed upstream pin is merged into `main`.
Shared configuration, Dockerfile, builder, lifecycle, or image-tooling changes rebuild all configured images.
The initial merge of the image tooling into `main` selects all configured packages and triggers their first publication after builds and tests pass.

The workflow selects affected packages and generates their package × architecture build matrix from [`packaging/images/config.json`](packaging/images/config.json).
Native runners build the DEBs and test the resulting images before publication jobs reuse the tested DEBs to publish multi-architecture images to GitHub Container Registry (GHCR).
Intermediate DEBs are retained as short-lived CI artifacts, not published to package repositories by this workflow.
See [the image documentation](packaging/images/README.md) for contents, naming, and local build commands.

Every merged upstream version receives its own image tag, even when builds finish out of order.
Publication jobs are serialized per component, retaining pending jobs rather than canceling them.
Each publication job checks the current tip of `main` for newer inputs targeting the same component and upstream version, using the affected-component selector.
It yields only to the tip, because a workflow run exists per push and the commits in between — those a rebase-merge or a multi-commit push brings in — never get a run of their own to publish the tag instead.
Only builds the tip itself supersedes are skipped, while unrelated commits and different version tags do not block publication.

Manual dispatch rebuilds and republishes the images for the versions `main` pins at the time it runs, and is not a required release step.
It cannot recover an older tag: the workflow reads each component’s version from the checked-out tree, so a dispatch after a pin has moved on republishes the newer version instead.

```sh
gh workflow run images.yml
```

To recover a tag whose publication failed, re-run the workflow run that was meant to publish it.
A re-run checks out the commit it was originally triggered for, so it reads that commit’s pin and publishes the version that was missed.
Re-running only the failed jobs reuses the DEBs the build jobs already tested, which are retained for 7 days.
Re-running all jobs rebuilds those DEBs from the same commit, which is the option once the artifacts have expired.

Should the run itself no longer be available, restore the pin in a commit on `main`.
The component is then selected through the ordinary path, and its tag is published again.

Publishing is restricted to the official repository’s `main` branch; pull requests and forks build and test without registry writes.
The repository’s Actions token needs permission to create or update its GHCR packages; maintainers should also verify package visibility and anonymous pull access when first enabling publication.

## Building on the Open Build Service

The Debian and Ubuntu packages on the [Open Build Service](https://build.opensuse.org/) (OBS) do not wait for a release tag either.
Each package is versioned by the upstream agent it ships, and released on its own when its inputs change.
The [Build on OBS workflow](.github/workflows/obs.yml) runs on every push to `main` and selects the packages the push changed, with the same rules as the package images: a pin under `packaging/common/<component>/` selects that component, and shared builder, lifecycle, or DEB-generation changes select all of them.
Changes to the workflow itself, or to the tools that plan and upload, select nothing.

For each selected package it generates the sources, commits them to [`home:opentelemetry:stable:build`](https://build.opensuse.org/project/show/home:opentelemetry:stable:build), and waits for that revision to build in every repository and architecture.
It releases the package to [`home:opentelemetry:stable`](https://build.opensuse.org/project/show/home:opentelemetry:stable), which publishes and signs the repositories, only once every build has succeeded.
Released versions accumulate there, so earlier versions stay installable.
A package whose regenerated sources are identical to what OBS already holds is neither committed nor released again.

The workflow can be dispatched to build packages without a change to them: the first upload, a single package, or another ref.

```sh
gh workflow run obs.yml -f packages=all
```

```sh
gh workflow run obs.yml -f packages=java,injector -f ref=main
```

Dispatched with `project=sandbox`, it builds in `home:opentelemetry:sandbox` and releases nothing, which is how a change is tried before it reaches users.

```sh
gh workflow run obs.yml -f project=sandbox -f packages=injector -f ref=my-branch
```

A run that committed a package but failed before releasing it, for example because OBS took longer than the job allows, leaves sources a re-run sees as unchanged.
Dispatch with `release_unchanged=true` to wait for those builds and release them.

The workflow authenticates as the release bot with the `OBS_USERNAME` and `OBS_PASSWORD` repository secrets.
Runs in forks always build in the sandbox, and pushes to a fork's `main` do not run it at all.

It builds with the Go toolchain pinned in `.go-version`, which Renovate bumps in a PR of its own.
That PR changes the `otel-config-check` binary the Python package ships, so expect the packages it is an input of to be released again after it merges.

## Mirroring to R2

The [mirror workflow](.github/workflows/mirror.yml) publishes the signed OBS `debian`, `ubuntu`, and `rpm` repositories to Cloudflare R2 after a successful stable release.
It copies the original metadata and packages and generates `rpm/opentelemetry.repo` with both package and repository signature checks enabled.
After publication, users can fetch the file at `https://packages.opentelemetry.io/rpm/opentelemetry.repo`, which redirects to the same path on the CDN.
The `baseurl` and `gpgkey` entries inside the file also use `https://packages.opentelemetry.io`.
GitHub Pages publishing and its install instructions remain separate until their retirement in phase 4.

The workflow uses the repository secrets `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`, and `R2_ENDPOINT`, and the `OBS_USERNAME` and `OBS_PASSWORD` that the OBS workflow already uses.
The token needs Object Read & Write access to the mirror bucket only; no Cloudflare cache-management token is needed.
Repository variables `R2_BUCKET` and `MIRROR_BASE_URL` override the upstream defaults `opentelemetry` and `https://packages.opentelemetry.io`, allowing a fork to use its own test bucket.
The official-repository guard must be restored after any temporary relaxation for fork testing.

### Dispatch and dry runs

Dispatch a dry run after a manual OBS release, a publishing configuration change, a public-key renewal, or a failed mirror run.
Dry runs perform signature and checksum verification, download new packages, and report uploads, metadata changes, retained unlisted packages, backups, and snapshot objects to prune.
They make no bucket writes.

```sh
gh workflow run mirror.yml -f dry_run=true
```

After reviewing the run's log and summary, dispatch publication explicitly.
The OBS workflow calls the same workflow with publication enabled automatically, only after every selected publish job succeeds.

```sh
gh workflow run mirror.yml -f dry_run=false
```

Automatic calls allow a 20-minute publication window.
During it, the mirror asks the OBS API for the state of every `home:opentelemetry:stable` repository and architecture, and fetches the origin only once all are published and none is marked dirty.
A release that skipped unchanged sources finds them published at once and ends as a successful no-op.
If OBS is still publishing when the window ends, the run fails without bucket writes; dispatch the mirror again once OBS has finished.

Manual dispatch also defaults its `wait` input to `20m`.
Set `wait` to `0s` to fetch the current published state immediately, without asking OBS.

### Failures and recovery

A signature, checksum, or immutable-name check failure stops preparation before any bucket writes.
Investigate a key-fingerprint failure against the OBS project key, and update the workflow pin only after confirming an intentional rotation.
Extending the expiration of the existing OBS key keeps its fingerprint and does not require changing the pin.
An actual key rotation requires coordinating the key change with package consumers.

An immutable package conflict means OBS or another writer reused a published filename for different bytes, or an existing object's stored SHA256 metadata is missing.
Do not delete or overwrite that package to force the sync through: package URLs are cached for 30 days.
Release a new OBS package revision with a new filename, or investigate and restore the missing stored SHA256 only after independently verifying the existing object.

An "older than the mirror's" failure means the origin served signed metadata generated before the metadata the bucket already holds, usually from a lagging fallback server.
Nothing is written; re-run the workflow once the origin serves current metadata again.

A metadata precondition failure means another writer changed an object after the run read it.
Re-run the workflow to plan against the latest state.
An interrupted write can leave packages uploaded without metadata, or metadata temporarily inconsistent; retries safely reuse matching package objects and complete the metadata update.
Backups are created only from internally consistent, signature-verified metadata, preserving earlier rollback points when repairing such an interruption.

### Rollback

Complete metadata backups live under `_snapshots/<UTC timestamp>/<repository>/`, with a `_complete` object written last.
The mirror retains the 10 newest complete backups per changed repository and prunes older ones only after successful publication.
It also prunes backups that a failed run left without `_complete` once they are a day old.
Packages and old RPM index objects remain available, so restoring metadata does not require restoring packages.
Do not overlap a manual restore with a mirror workflow run.

Every mirror run publishes what OBS serves at the time, so the next release would undo a rollback while OBS still serves the bad metadata.
Before restoring, pause the mirror by setting the repository variable `MIRROR_PAUSED` to `true`, which skips every run, automatic or dispatched.

```sh
gh variable set MIRROR_PAUSED --body true
```

Use an S3 client with the same bucket-scoped credentials and R2 endpoint to list snapshots.
For the AWS CLI examples below, supply `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` through the environment and set `AWS_DEFAULT_REGION=auto`; do not put credential values in commands or shell history.
Also set `AWS_REQUEST_CHECKSUM_CALCULATION=when_required` and `AWS_RESPONSE_CHECKSUM_VALIDATION=when_required`, as the mirror does for R2 compatibility; recent AWS CLI versions otherwise add checksums to every upload by default.
`R2_BUCKET` and `R2_ENDPOINT` refer to the same configuration as the workflow.

```sh
aws s3 ls "s3://$R2_BUCKET/_snapshots/" --endpoint-url "$R2_ENDPOINT"
```

Choose a timestamp and repository, and download that prefix to a local directory.
Confirm its `_complete` object exists, and verify its signatures against the trusted OBS key before restoring it.
Do not restore an old key after a key rotation without coordinating client trust.

```sh
aws s3 cp "s3://$R2_BUCKET/_snapshots/$SNAPSHOT/$RESTORE_REPO/" "./mirror-rollback/$RESTORE_REPO/" --recursive --endpoint-url "$R2_ENDPOINT"
```

Restore only metadata, in the order below, stopping immediately if any copy fails.
Never copy `_complete` into the live repository, and never run `sync --delete` against the bucket.
The placeholder `$file` is each path from the appropriate ordered list, relative to the repository directory.

| Repository | Ordered paths to copy |
| --- | --- |
| `debian`, `ubuntu` | `Release.key`, `Packages.gz`, `Packages`, `Release`, `Release.gpg`, `InRelease` |
| `rpm` | `repodata/repomd.xml.key`, all backed-up `repodata/*.xml.gz`, `repodata/repomd.xml`, `repodata/repomd.xml.asc`, and `opentelemetry.repo` if present |

```sh
aws s3 cp "./mirror-rollback/$RESTORE_REPO/$file" "s3://$R2_BUCKET/$RESTORE_REPO/$file" --endpoint-url "$R2_ENDPOINT"
```

Metadata is cached at the edge for 5 minutes, so allow that interval for a rollback to reach clients.
Immediately after either a publication or rollback, independently cached metadata can cause a transient apt hash mismatch or dnf metadata-signature error; retry after the cache expires.
No package objects are replaced during either operation.

Once OBS serves good metadata again, delete the variable to resume mirroring, and dispatch a dry run to review what the next publication will change.

```sh
gh variable delete MIRROR_PAUSED
```

The [mirror library documentation](pkg/mirror/README.md) lists every configuration variable and flag for local runs.
Runtime credentials are always supplied through the environment.

## One-time GitHub Pages setup

Deploying only pushes the `gh-pages` branch; serving it requires GitHub Pages to be enabled once in the repository settings ("Deploy from a branch", branch `gh-pages`, path `/`).
Until Pages is enabled, the publish workflow succeeds but nothing is served at the repository's `github.io` URL.

## Testing the publishing pipeline in a fork

The Publish Package Repositories workflow has no repository guard and computes the repository URL from the repository owner, so it works unmodified in a fork.
Create a release in the fork with `.deb` and `.rpm` assets attached (for example, re-using the artifacts of a Build workflow run), enable GitHub Pages on the `gh-pages` branch, and the repositories publish under the fork's `github.io` URL.
