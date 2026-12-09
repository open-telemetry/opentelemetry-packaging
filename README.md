# OpenTelemetry Packaging

The Packaging SIG delivers a streamlined, product-like experience for monitoring applications on virtual Linux hosts.
It combines the [OpenTelemetry Injector](https://github.com/open-telemetry/opentelemetry-go-instrumentation/tree/main/internal/pkg/inject), [OpenTelemetry eBPF Instrumentation (OBI)](https://github.com/open-telemetry/opentelemetry-go-instrumentation), and the [OpenTelemetry Collector](https://github.com/open-telemetry/opentelemetry-collector) into modular system packages.
Users can achieve observability through a single command:

```sh
{apt|yum} install opentelemetry
```

## Installing

The packages are built and signed on the [Open Build Service](https://build.opensuse.org/project/show/home:opentelemetry:stable) and served from `packages.opentelemetry.io`.
Debian 12 and newer, Ubuntu 22.04 and newer, and Fedora and RHEL-compatible distributions (EL 9 and newer) are supported, on `x86_64` and `aarch64`.
Both package managers verify the repository signature, so there is no need to disable signature checks.

### Packages

The `opentelemetry` package pulls in every component.
To instrument a single language, install the injector and that language's package.
The language packages only suggest the injector, so without it the agents are installed but nothing loads them automatically.

| Package | Contents |
| --- | --- |
| `opentelemetry-injector` | `LD_PRELOAD` injector that loads the agents into every process automatically |
| `opentelemetry-java-autoinstrumentation` | Java agent |
| `opentelemetry-nodejs-autoinstrumentation` | Node.js agent |
| `opentelemetry-dotnet-autoinstrumentation` | .NET agent |
| `opentelemetry-python-autoinstrumentation` | Python agent |

### Debian

#### Repository

Create the directory for third-party signing keys, if it does not exist yet:

```sh
sudo install -d -m 0755 /etc/apt/keyrings
```

Download the repository signing key:

```sh
curl -fsSL https://packages.opentelemetry.io/debian/Release.key | sudo tee /etc/apt/keyrings/opentelemetry.asc > /dev/null
```

Add the repository:

```sh
sudo tee /etc/apt/sources.list.d/opentelemetry.sources > /dev/null <<EOF
Types: deb
URIs: https://packages.opentelemetry.io/debian/
Suites: ./
Signed-By: /etc/apt/keyrings/opentelemetry.asc
EOF
```

#### Installation

Refresh the package index:

```sh
sudo apt update
```

Install the full auto-instrumentation suite:

```sh
sudo apt install opentelemetry
```

Alternatively, install the injector and a single language:

<details>
<summary>Java</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-java-autoinstrumentation
```

</details>

<details>
<summary>Node.js</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-nodejs-autoinstrumentation
```

</details>

<details>
<summary>.NET</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-dotnet-autoinstrumentation
```

</details>

<details>
<summary>Python</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-python-autoinstrumentation
```

</details>

### Ubuntu

#### Repository

Create the directory for third-party signing keys, if it does not exist yet:

```sh
sudo install -d -m 0755 /etc/apt/keyrings
```

Download the repository signing key:

```sh
curl -fsSL https://packages.opentelemetry.io/ubuntu/Release.key | sudo tee /etc/apt/keyrings/opentelemetry.asc > /dev/null
```

Add the repository:

```sh
sudo tee /etc/apt/sources.list.d/opentelemetry.sources > /dev/null <<EOF
Types: deb
URIs: https://packages.opentelemetry.io/ubuntu/
Suites: ./
Signed-By: /etc/apt/keyrings/opentelemetry.asc
EOF
```

#### Installation

Refresh the package index:

```sh
sudo apt update
```

Install the full auto-instrumentation suite:

```sh
sudo apt install opentelemetry
```

Alternatively, install the injector and a single language:

<details>
<summary>Java</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-java-autoinstrumentation
```

</details>

<details>
<summary>Node.js</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-nodejs-autoinstrumentation
```

</details>

<details>
<summary>.NET</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-dotnet-autoinstrumentation
```

</details>

<details>
<summary>Python</summary>

```sh
sudo apt install opentelemetry-injector opentelemetry-python-autoinstrumentation
```

</details>

### Fedora, RHEL, and derivatives

#### Repository

Add the repository.
The file enables package and repository metadata signature checks, and fetches the signing key from the same host.

```sh
sudo curl -fsSL -o /etc/yum.repos.d/opentelemetry.repo https://packages.opentelemetry.io/rpm/opentelemetry.repo
```

#### Installation

Install the full auto-instrumentation suite:

```sh
sudo dnf install opentelemetry
```

Alternatively, install the injector and a single language:

<details>
<summary>Java</summary>

```sh
sudo dnf install opentelemetry-injector opentelemetry-java-autoinstrumentation
```

</details>

<details>
<summary>Node.js</summary>

```sh
sudo dnf install opentelemetry-injector opentelemetry-nodejs-autoinstrumentation
```

</details>

<details>
<summary>.NET</summary>

```sh
sudo dnf install opentelemetry-injector opentelemetry-dotnet-autoinstrumentation
```

</details>

<details>
<summary>Python</summary>

```sh
sudo dnf install opentelemetry-injector opentelemetry-python-autoinstrumentation
```

</details>

> [!NOTE]
> On EL 9 (RHEL 9, AlmaLinux 9, Rocky Linux 9), the default `python3` package is Python 3.9, which the Python auto-instrumentation does not support: it needs CPython 3.10 to 3.13.
> Fedora 43 and 44 have the same problem with Python 3.14.
> On these hosts, `sudo dnf install opentelemetry` leaves out `opentelemetry-python-autoinstrumentation` unless a supported Python version is installed, and says so.
> To instrument Python applications, run them on a newer interpreter from AppStream, such as `python3.11` or `python3.12`, and install the Python package by name, which `dnf` does not do on its own after the fact.
>
> ```sh
> sudo dnf install python3.11
> ```
>
> ```sh
> sudo dnf install opentelemetry-python-autoinstrumentation
> ```
>
> A host that installed the metapackage before this change keeps the Python package on upgrade.
> If none of its Python versions is supported, remove it, which leaves the metapackage in place.
>
> ```sh
> sudo dnf remove opentelemetry-python-autoinstrumentation
> ```

### Installing a specific version

The commands above install the latest packages.
To match a version you tested, or to roll back a regression, install a specific version and keep it from being upgraded.
The examples use the Java agent; the commands are the same for every package.

#### Reading a version

A package version has the form `<component version>-<package release>`, for example `2.34.0-6.1`.
The component version, `2.34.0`, is the version of the upstream agent or injector that the package ships.
The package release, `6.1`, counts the packaging changes made at that component version, so a higher release ships the same agent with newer packaging.
When several releases of the same component version are available, pick the highest one.

A release of a package normally has the same version string in the Debian, Ubuntu, and RPM repositories.
The repositories keep earlier versions, but the project does not guarantee how long a version stays available.

#### Listing available versions

<details>
<summary>Debian and Ubuntu</summary>

List every version in the repository:

```sh
apt list --all-versions opentelemetry-java-autoinstrumentation
```

To also see which version is installed and which one APT would install, use:

```sh
apt-cache policy opentelemetry-java-autoinstrumentation
```

</details>

<details>
<summary>Fedora, RHEL, and derivatives</summary>

List every version in the repository:

```sh
dnf list --showduplicates opentelemetry-java-autoinstrumentation
```

</details>

#### Installing a version

<details>
<summary>Debian and Ubuntu</summary>

Append `=` and the version to the package name:

```sh
sudo apt install opentelemetry-java-autoinstrumentation=2.34.0-6.1
```

To get the highest package release of a component version, use a pattern instead of the full version:

```sh
sudo apt install 'opentelemetry-java-autoinstrumentation=2.34.0-*'
```

To go back to a version older than the installed one, add `--allow-downgrades`:

```sh
sudo apt install --allow-downgrades opentelemetry-java-autoinstrumentation=2.33.1-6.1
```

</details>

<details>
<summary>Fedora, RHEL, and derivatives</summary>

Append `-` and the version to the package name:

```sh
sudo dnf install opentelemetry-java-autoinstrumentation-2.34.0-6.1
```

With only the component version, such as `opentelemetry-java-autoinstrumentation-2.34.0`, dnf installs its highest package release.
`dnf install` also downgrades when the requested version is older than the installed one, and `dnf downgrade` does the same explicitly:

```sh
sudo dnf downgrade opentelemetry-java-autoinstrumentation-2.34.0-2.1
```

</details>

#### Keeping a version

An installed version is replaced by the latest one at the next `apt upgrade` or `dnf upgrade`, unless you hold it.

<details>
<summary>Debian and Ubuntu</summary>

Hold the package:

```sh
sudo apt-mark hold opentelemetry-java-autoinstrumentation
```

APT then skips the package when upgrading.
To change its version later, release the hold first:

```sh
sudo apt-mark unhold opentelemetry-java-autoinstrumentation
```

Alternatively, an APT preferences pin keeps a component version while still taking its newer package releases.
Create `/etc/apt/preferences.d/opentelemetry-java-autoinstrumentation`:

```sh
sudo tee /etc/apt/preferences.d/opentelemetry-java-autoinstrumentation > /dev/null <<EOF
Package: opentelemetry-java-autoinstrumentation
Pin: version 2.34.0-*
Pin-Priority: 1001
EOF
```

A priority above 1000 also lets APT move a newer installed version back to the pinned one; pass `--allow-downgrades` to `apt upgrade` for that.

</details>

<details>
<summary>Fedora, RHEL, and derivatives</summary>

The `versionlock` command locks the installed version.
It is built into dnf5 on Fedora 41 and newer.
On EL 9, install the plugin that provides it:

```sh
sudo dnf install 'dnf-command(versionlock)'
```

Lock the installed version:

```sh
sudo dnf versionlock add opentelemetry-java-autoinstrumentation
```

Release the lock:

```sh
sudo dnf versionlock delete opentelemetry-java-autoinstrumentation
```

</details>

#### Specific versions and the metapackage

The `opentelemetry` metapackage depends on the other packages without versions.
Installing it adds the latest version of every package that is not installed yet, and it does not hold anything.
To use specific versions with the metapackage, install and hold the individual packages: the metapackage accepts the versions that are installed, and upgrades leave the held packages alone.

<details>
<summary>Debian and Ubuntu</summary>

Install the metapackage together with the specific versions:

```sh
sudo apt install opentelemetry opentelemetry-injector=0.11.0-5.1 opentelemetry-java-autoinstrumentation=2.33.1-6.1
```

Hold those versions:

```sh
sudo apt-mark hold opentelemetry-injector opentelemetry-java-autoinstrumentation
```

</details>

<details>
<summary>Fedora, RHEL, and derivatives</summary>

Install the specific versions:

```sh
sudo dnf install opentelemetry-injector-0.12.1-4.1 opentelemetry-java-autoinstrumentation-2.34.0-2.1
```

Lock them:

```sh
sudo dnf versionlock add opentelemetry-injector opentelemetry-java-autoinstrumentation
```

Install the metapackage, which adds the latest version of the remaining packages:

```sh
sudo dnf install opentelemetry
```

</details>

## Configuring where telemetry goes

By default, every auto-instrumentation package exports OTLP to `localhost` (`localhost:4317` for OTLP/gRPC, and `localhost:4318` for OTLP/HTTP).
Point it at a real destination with one of the two options below.

### Option 1: Declarative SDK configuration file

Every language package installs a reference declarative configuration file at `/etc/opentelemetry/<language>/otel-config.yaml`, tailored to that language.
Use it as a starting point: copy or adapt it to a location of your choice.
The schema is portable across all supported languages, but each reference file carries only the sections and guidance relevant to its SDK — for example, the `.NET` file lists the `instrumentation/development` section that `.NET` requires and the others omit.
The reference files interpolate the OTLP endpoint, headers, and service name from environment variables the injector injects, so `default_env.conf` remains the single source of credentials whether or not declarative configuration is active.

Set the destination endpoint and any required headers, for example an API key:

```sh
cat <<'EOF' | sudo tee -a /etc/opentelemetry/injector/default_env.conf
OTEL_EXPORTER_OTLP_ENDPOINT=https://otlp.example.com
OTEL_EXPORTER_OTLP_HEADERS=api-key=REPLACE_ME
EOF
```

Activate your configuration file by setting `OTEL_CONFIG_FILE` to the path where you placed it:

```sh
cat <<'EOF' | sudo tee -a /etc/opentelemetry/injector/default_env.conf
OTEL_CONFIG_FILE=/etc/opentelemetry/config.yaml
EOF
```

.NET additionally requires:

```sh
cat <<'EOF' | sudo tee -a /etc/opentelemetry/injector/default_env.conf
OTEL_EXPERIMENTAL_FILE_BASED_CONFIGURATION_ENABLED=true
EOF
```

Restart the instrumented applications for the new environment to take effect.
Every instrumented process on the host now exports directly to the configured endpoint; there is no local relay.

This option is validated by `Test<Language>DeclarativeConfiguration` in `packaging/tests/{java,nodejs,dotnet,python}/`, which points the shipped configuration file at a test sink and asserts telemetry arrives.

### Option 2: A local Collector

Leave the auto-instrumentation packages at their defaults — SDKs export OTLP to `localhost:4317` — and install an [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) on the same host to receive that traffic and forward it onward.
This is the arrangement to prefer when several instrumented services on the same host should share one egress point, one set of credentials, and one place to apply processors like batching, retries, resource enrichment, or attribute scrubbing before data leaves the host.
Install the upstream release directly from the [OpenTelemetry Collector releases](https://github.com/open-telemetry/opentelemetry-collector-releases/releases) page, substituting the version below.

On Debian and Ubuntu:

```sh
curl -LO https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v0.156.0/otelcol_0.156.0_linux_amd64.deb
```

```sh
sudo dpkg -i otelcol_0.156.0_linux_amd64.deb
```

On Fedora, RHEL, and derivatives:

```sh
curl -LO https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v0.156.0/otelcol_0.156.0_linux_amd64.rpm
```

```sh
sudo rpm -ivh otelcol_0.156.0_linux_amd64.rpm
```

Edit `/etc/otelcol/config.yaml` to keep the `otlp` receiver on `localhost`, matching what the SDKs already talk to, and export outward instead of upstream's default `debug` exporter:

```yaml
receivers:
   otlp:
     protocols:
       grpc:
         endpoint: 127.0.0.1:4317
       http:
         endpoint: 127.0.0.1:4318

exporters:
  otlphttp:
    endpoint: https://otlp.example.com
    headers:
      api-key: REPLACE_ME

service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [otlphttp]
    metrics:
      receivers: [otlp]
      exporters: [otlphttp]
    logs:
      receivers: [otlp]
      exporters: [otlphttp]
```

Restart the service for the new configuration to take effect:

```sh
sudo systemctl restart otelcol
```

## Package images

[Package-image tooling](packaging/images/README.md) distributes package contents in OCI image format.
A shared Dockerfile extracts each selected DEB and copies all package-owned contents into a BusyBox image at their installed paths, without package-manager state or hook-generated files.
The [image configuration](packaging/images/config.json) defines the supported packages, architectures, and publication matrix.
Version-pin updates merged into `main` publish the affected images automatically, independently of system-package releases.

## Current scope

The original scope is defined by the approved [System Packages](https://github.com/open-telemetry/community/blob/main/projects/packaging.md) project.

Package images also distribute package contents as container images.

### Infrastructure and packaging

- Establish APT and RPM repository infrastructure for OpenTelemetry packages
- Publish modular system packages for the Injector, OBI, and language-specific auto-instrumentation (Java, .NET, Node.js, Python)
- Integrate existing OpenTelemetry Collector packages into repositories
- Define versioning policies aligned with Debian, Ubuntu, and Red Hat practices

### Design principles

- Make declarative configuration a foundational element.
- Enable vendor packages to provide alternatives to upstream offerings.
- Ensure OBI and the Injector operate cohesively without double instrumentation.
- Adhere to Filesystem Hierarchy Standard (FHS) and packaging best practices.

### Out of scope

- Operating systems beyond Debian and RHEL derivatives.
- Profilers integration.

## Contributing

For more details on the project proposal, see the [community project page](https://github.com/open-telemetry/community/blob/main/projects/packaging.md).

[SIG meetings](https://www.google.com/url?q=https://zoom.us/j/93361845299?pwd%3DahGkKCqKCBxKtbWDlALJwcwqZo3GBX.1&sa=D&source=calendar&ust=1779485312363010&usg=AOvVaw0_s1RG9qCfUqT1yNjqgzWj) ([minutes](https://docs.google.com/document/d/1NDY0rpntHeyEvx9xUg9WdiNyWa7Gq8YKUdjfM1a36GI)) are held weekly on Wednesdays at 10 AM PT.

## Maintainers

- [Antoine Toulme](https://github.com/atoulme), [Splunk](https://www.splunk.com/)
- [Damien Mathieu](https://github.com/dmathieu), [Elastic](https://www.elastic.co/)
- [Denys Sedchenko](https://github.com/x1unix), [Grafana Labs](https://grafana.com/)
- [Douglas Camata](https://github.com/douglascamata), [Coralogix](https://coralogix.com/)
- [Michele Mancioppi](https://github.com/mmanciop), [Dash0](https://www.dash0.com/)

For more information about the maintainer role, see the [community repository](https://github.com/open-telemetry/community/blob/main/guides/contributor/membership.md#maintainer).

## Approvers

- [Diego Hurtado](https://github.com/ocelotl), Dash0


For more information about the approver role, see the [community repository](https://github.com/open-telemetry/community/blob/main/guides/contributor/membership.md#approver).
