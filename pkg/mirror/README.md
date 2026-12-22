# Repository mirror

`cmd/repo-mirror` verifies the stable repositories published by OBS and copies them to Cloudflare R2 without changing the signed bytes.
`pkg/mirror` contains the origin verifier, sync planner, conditional S3 writer, metadata backups, and retention logic.
The only generated repository file is `rpm/opentelemetry.repo`, which points at the configured public mirror and enables package and metadata signature checks.
The mirror also renders standalone HTML landing pages from the templates in [`site/`](site): `index.html` at the bucket root for every repository, and `<repository>/index.html` for each one.

To review the pages locally, render them without network access or credentials:

```sh
MIRROR_BASE_URL=https://packages.opentelemetry.io MIRROR_REPOS=debian,ubuntu,rpm go run ./cmd/repo-mirror -render-site build/site
```

## Configuration

Every setting below is required, except `MIRROR_DRY_RUN` and `MIRROR_WAIT`.
The OBS settings are required only when `MIRROR_WAIT` is longer than zero.
Flags override environment variables, including an explicitly false `-dry-run=false`.
Credential values have no corresponding flags.

The command builds a `Config` with `ConfigFromEnv`, registers overrides with `MountConfigFlags`, parses its flag set, and passes the result to `Run`, which calls `Config.Validate` before any network request.
Configuration values remain strings until validation so an explicit flag can replace an invalid environment value.
`Run` receives the configuration and a logging callback, and returns the sync result; the command writes the result to stdout and the GitHub job summary.

| Environment variable | Flag | Purpose |
| --- | --- | --- |
| `MIRROR_ORIGIN` | `-origin` | Origin base URL, without a repository suffix. |
| `MIRROR_FALLBACK_ORIGIN` | `-fallback-origin` | Fallback base URL for failed requests or checksums. |
| `MIRROR_REPOS` | `-repos` | Comma-separated repository names; `rpm` uses RPM metadata, others use flat DEB metadata. |
| `MIRROR_KEY_FINGERPRINT` | `-key-fingerprint` | Full primary signing-key fingerprint. |
| `MIRROR_BASE_URL` | `-base-url` | Public base URL used for `baseurl` and `gpgkey` in the generated RPM repo file. The upstream workflow uses `https://packages.opentelemetry.io`. |
| `MIRROR_SNAPSHOTS` | `-snapshots` | Positive number of complete metadata backups to retain per repository. |
| `MIRROR_DRY_RUN` | `-dry-run` | Verify and report without bucket writes; false when unset. |
| `MIRROR_WAIT` | `-wait` | Bounded publication wait, as a Go duration; zero when unset. |
| `MIRROR_OBS_PROJECT` | `-obs-project` | OBS project the origin serves, whose repository states end the publication wait. |
| `OBS_USERNAME` | None. | OBS account used to read the repository states, supplied through the environment. |
| `OBS_PASSWORD` | None. | Password of that OBS account, supplied through the environment. |
| `R2_ENDPOINT` | `-endpoint` | Account S3 endpoint, without the bucket or a path. |
| `R2_BUCKET` | `-bucket` | Target bucket. |
| `R2_ACCESS_KEY_ID` | None. | Bucket-scoped access key, supplied through the environment. |
| `R2_SECRET_ACCESS_KEY` | None. | Bucket-scoped secret key, supplied through the environment. |

The [workflow](../../.github/workflows/mirror.yml) supplies the upstream values; the tool has no production defaults.
All missing required settings are reported together before any network requests.
For local verification, populate the environment and run a dry run.

```sh
MIRROR_DRY_RUN=true go run ./cmd/repo-mirror
```

## Sync behavior

The tool verifies the pinned key, signatures, metadata checksums, and each new package's SHA256 and size before writing to R2.
Unchanged package entries require no request to the bucket's package objects, and same-name content changes fail.
Origin metadata generated before the bucket's, by the Release `Date` or the repomd.xml `revision`, also fails, so a lagging fallback server cannot roll the mirror back.
New packages stream into a private temporary directory, which is removed on completion or failure.
Dry runs follow the same verification and download path as publication.

All packages upload first, using single-part conditional puts with their verified SHA256 stored as user metadata.
Metadata follows in key, index, and signed-entry-point order, guarded by the ETags read during planning, and with `Cache-Control: no-cache` so the CDN revalidates it on every request.
An interrupted package upload is reused only when its stored hash and size match; a metadata conflict stops the run for a new plan.
The release runbook documents [recovery and rollback](../../RELEASING.md#mirroring-to-r2).

The landing pages are compared with the bucket on every run, including runs with no repository changes, and written last with the same ETag conditions as metadata.
They set `Cache-Control: public, max-age=3600`, because a stale page, unlike stale metadata, breaks nothing.

The publication wait polls the OBS API for the state of every repository and architecture of `MIRROR_OBS_PROJECT`.
The origin is fetched once, after all configured repositories are published and none is marked dirty.
A window that ends while OBS is still publishing fails the run before any fetch, and verification failures never authorize writes.

## Tests

Signed local fixtures exercise DEB and RPM verification, origin fallback, and republication during a fetch.
Planner and publisher tests cover immutable package names, interrupted runs, write order, metadata races, valid backup selection, retention, and absence of writes during a dry run or failed verification.
The S3 adapter tests run the real SDK against gofakes3’s in-memory backend, including conditional writes, SHA256 user metadata, pagination, and R2-compatible checksum settings.

```sh
go test -race ./pkg/mirror ./cmd/repo-mirror
```
