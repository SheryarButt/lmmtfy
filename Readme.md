# LMMTFY (Let Me Mirror That For You)

A Go-native tool for mirroring Helm charts and container images to private registries.

## Features

- **Depth-first Helm chart mirroring** with automatic dependency resolution
- **Two dependency modes**: bundle dependencies into one self-contained chart, or
  publish each as a chart in its own right
- **Intelligent image detection** from various YAML declaration formats, verified
  against what the chart actually renders
- **Format-preserving rewrites**: only the image values change, so comments,
  indentation and unrelated settings survive untouched
- **Multi-architecture container image support** using skopeo or Docker
- **Standalone image mirroring** for individual container images
- **Dry-run mode** for testing without actual mirroring
- **Concurrent processing** for faster mirroring operations
- **Keeps going after a failure**, mirroring everything it can and reporting
  every problem at the end
- **Dependency tree summary** of everything a run touched, and a
  `dependency-tree` command to inspect a chart without mirroring it
- **OCI registry support** for both charts and images

## Prerequisites

- Go 1.21 or later (to build from source)
- Helm 3.8 or later for OCI registries, and 3.13 or later to use the
  `plainHTTPRegistries` and `insecureTLSRegistries` options, which pass helm's
  `--plain-http` and `--insecure-skip-tls-verify` flags. Earlier versions reject
  those flags as unknown.
- Skopeo, or Docker

Either copier works, but they are not equivalent: skopeo copies the manifest as
published and so preserves every architecture, while Docker resolves an image to
a single platform. LMMTFY prefers skopeo and warns when it falls back to Docker.
Skopeo has no Windows build, so on Windows the Docker copier is the only option
and multi-architecture manifests cannot be preserved.

## Installation

### From Source

```bash
git clone https://github.com/sheryarbutt/lmmtfy.git
cd lmmtfy
make build
```

### Using Go Install

```bash
go install github.com/sheryarbutt/lmmtfy@latest
```

### Download Binary

Prebuilt binaries are published to the
[releases page](https://github.com/sheryarbutt/lmmtfy/releases) for tagged
versions. No release has been tagged yet, so build from source or use
`go install` in the meantime.

### Docker

The image ships helm, skopeo and the docker client, so it needs no tooling on the
host. Mount your registry credentials and a directory for the output:

```bash
docker build -t lmmtfy .

docker run --rm \
  -v "$HOME/.docker:/root/.docker:ro" \
  -v "$HOME/.config/helm:/root/.config/helm:ro" \
  -v "$PWD:/work" \
  lmmtfy --config /work/config.yaml --dry-run --output-dir /work/output
```

## Process

### Helm Charts

Depth first approach for Helm chart mirroring:

1. **Pull the chart** and render it to determine the images it actually deploys
2. **Mirror those images** to the target registry
3. **Repoint values.yaml** at the mirrored copies, editing only the image values
   and leaving comments, indentation and every other setting untouched
4. **Process dependencies** according to the dependency mode (below)
5. **Package and push** the result to the target chart registry

Charts are rendered with `helm template` before anything is rewritten, because
values.yaml alone does not always determine the tag. A chart that defaults an
empty tag to its appVersion with a `v` prefix declares `2.10.1` in values while
deploying `v2.10.1`; mirroring the declared tag would copy an image that does not
exist. Rendering also reveals where a parent chart overrides a subchart's image.
When a chart cannot be rendered, its declared values are used instead.

### Dependency Modes

Set with `--dependency-mode`, or `options.dependencyMode` in the config file.

**`bundled`** (default) publishes one self-contained chart. Dependencies stay
vendored under `charts/` with their images repointed, so installing the chart
pulls nothing from upstream. Choose this to keep a single artifact per chart.

**`recursive`** publishes each dependency to the chart registry as a chart in its
own right, then repoints the parent's `Chart.yaml` at it and pins the version
that was actually mirrored (a declared range such as `1.0.*` becomes `1.0.0`).
Choose this to consume the subcharts independently.

In both modes the vendored subcharts are rewritten, because a vendored copy takes
precedence over `Chart.yaml` when the chart is installed. In `recursive` mode the
vendored copies are then refreshed from the target registry so `charts/` and
`Chart.yaml` agree; where that is not possible, the rewritten copies are kept and
the chart remains correct, just self-contained.

### Image Detection

LMMTFY parses values.yaml as YAML and recognizes these declaration forms:

```yaml
# Simple image reference
image: quay.io/kubermatic-mirror/images/velero-plugin-for-aws:v1.10.0

# Structured format
image:
  repository: my-registry.example.com/cortex
  tag: "v1.2.3"

# Complex format with registry
image:
  registry: docker.io
  repository: bitnami/memcached-exporter
  tag: 0.11.2-debian-11-r0
  digest: sha256:abcd1234

# An empty tag means the chart's appVersion
image:
  repository: quay.io/prometheus/prometheus
  tag: ""

# Repository in the image value, version in a sibling key, which the
# chart's templates join back together
etcd:
  image: quay.io/coreos/etcd
  tag: v3.5.28
```

In the last form both keys are rewritten, since writing the whole reference into
`image` would leave `tag` to be joined on again and produce `repo:tag:tag`. A
value that already names a version is taken as complete, and its siblings left
alone.

Declarations whose values are Helm template expressions are left alone, since
their value is not known until install time. Images hardcoded in `templates/`
rather than declared in values are reported by the render step but cannot be
rewritten, because there is no values entry to point elsewhere.

### Image Mirroring

- Supports both skopeo and Docker for image operations
- Preserves multi-architecture manifests when using skopeo
- Handles image references with tags, digests, or both
- Copies images concurrently, and reports every failure rather than stopping at
  the first
- Automatically updates all image references in Helm charts

### Target Image Names

An image keeps only the last segment of its path, so that the result fits
registries that allow a single level below the namespace, as Docker Hub does with
`user/repo`:

| Source | Target under `docker.io/sheryarbutt` |
| --- | --- |
| `quay.io/prometheus/prometheus:v2.48.0` | `docker.io/sheryarbutt/prometheus:v2.48.0` |
| `nginx:1.20` | `docker.io/sheryarbutt/nginx:1.20` |
| `quay.io/kubermatic-mirror/images/velero-plugin-for-aws:v1.10.0` | `docker.io/sheryarbutt/velero-plugin-for-aws:v1.10.0` |

Flattening can map two different images onto one name — `quay.io/prometheus/prometheus`
and `docker.io/library/prometheus` both end at `prometheus`. LMMTFY detects that
before copying anything and stops, rather than letting one silently overwrite the
other. Mirror the conflicting images in separate runs using different target
namespaces.

A digest is used to fetch the source when one is given, but is not carried into
the target reference: the mirrored copy is addressed by tag. An image given only
by digest is published under a tag derived from it, so `nginx@sha256:abcd1234`
becomes `nginx:sha256-abcd1234`.

## Configuration

Create a `config.yaml` file:

```yaml
charts:
  - name: cortex
    repository: oci://quay.io/kubermatic-mirror/helm-charts
    versions: ["2.1.0"]
  - name: prometheus
    repository: https://prometheus-community.github.io/helm-charts
    versions: ["25.8.0"]

images:
  - source: velero/velero:v1.13.0
  - source: coredns/coredns:1.11.1
  - source: quay.io/prometheus/prometheus:v2.48.0

target:
  containerRegistry: docker.io/sheryarbutt
  chartRegistry: oci://quay.io/sheryar_butt/charts
```

`versions` may be omitted to mirror the latest published version, and accepts
semver ranges as well as exact versions. `chartRegistry` is required only when
charts are listed.

### Options

Every setting has a working default, so the `options` block may be omitted.

```yaml
options:
  # bundled (default) or recursive
  dependencyMode: bundled
  # auto (default, prefers skopeo), skopeo, or docker
  imageTool: auto
  # how many images to copy at once (default 4)
  concurrency: 4
  # cap dependency recursion; 0 (default) means unlimited
  maxDepth: 0
  # registries served over HTTP rather than HTTPS
  plainHTTPRegistries:
    - registry.internal:5000
  # registries whose TLS certificate should not be verified
  insecureTLSRegistries:
    - registry.internal
  # values supplied only so charts that need them will render, which is how
  # image tags are confirmed
  renderSet:
    - externalHostname=example.com
  renderValues:
    - ./values-for-render.yaml
```

Transport settings are per registry host, so a public source over verified HTTPS
can be mirrored into an internal registry over HTTP in the same run.

## Usage

### Using Configuration File

```bash
# Mirror all charts and images from config
lmmtfy --config config.yaml

# Dry run mode (no actual mirroring)
lmmtfy --config config.yaml --dry-run --output-dir ./output
```

### Command Line Options

```bash
# Mirror a single chart from an OCI registry, where the reference
# includes the chart name
lmmtfy --chart oci://quay.io/kubermatic-mirror/helm-charts/cortex \
       --chart-version 2.1.0 \
       --chart-registry oci://quay.io/sheryar_butt/charts \
       --container-registry docker.io/sheryarbutt

# Mirror a single chart from a classic HTTP repository, whose URL does
# not contain the chart name
lmmtfy --chart prometheus \
       --chart-repo https://prometheus-community.github.io/helm-charts \
       --chart-version 25.8.0 \
       --chart-registry oci://quay.io/sheryar_butt/charts \
       --container-registry docker.io/sheryarbutt

# Publish each dependency as a chart in its own right
lmmtfy --chart oci://quay.io/kubermatic-mirror/helm-charts/cortex \
       --chart-registry oci://quay.io/sheryar_butt/charts \
       --container-registry docker.io/sheryarbutt \
       --dependency-mode recursive

# Mirror a single image
lmmtfy --image velero/velero:v1.13.0 \
       --container-registry docker.io/sheryarbutt

# Mirror into an internal registry served over HTTP
lmmtfy --image nginx:latest \
       --container-registry registry.internal:5000/mirror \
       --plain-http-registry registry.internal:5000

# Dry run for testing
lmmtfy --image nginx:latest \
       --container-registry docker.io/sheryarbutt \
       --dry-run --output-dir ./output
```

### Command Line Flags

| Flag | Description |
| --- | --- |
| `--config` | Path to a configuration file (defaults to `./config.yaml` when present) |
| `--chart` | Chart to mirror: an `oci://` reference including the chart name, or a chart name when `--chart-repo` is given |
| `--chart-repo` | Repository hosting the chart, for classic HTTP repositories |
| `--chart-version` | Chart version or semver range (default: the latest published version) |
| `--chart-registry` | Target chart registry (must be `oci://`) |
| `--container-registry` | Target container registry |
| `--image` | Container image to mirror |
| `--dependency-mode` | `bundled` (default) or `recursive` |
| `--image-tool` | `auto` (default), `skopeo` or `docker` |
| `--concurrency` | How many images to copy at once (default 4) |
| `--plain-http-registry` | Registry host served over HTTP (repeatable) |
| `--insecure-tls-registry` | Registry host whose TLS certificate is not verified (repeatable) |
| `--render-set` | Value a chart needs before it will render, as `key=value` (repeatable) |
| `--render-values` | Values file a chart needs before it will render (repeatable) |
| `--dry-run` | Do everything except push |
| `--output-dir` | Where to write rewritten charts and packaged archives; kept after the run |
| `--log-level` | `debug`, `info` (default), `warn` or `error` |

### Commands

| Command | Description |
| --- | --- |
| `lmmtfy` | Mirror the charts and images named by a config file or by flags |
| `lmmtfy dependency-tree CHART` | Print a chart's dependency tree without mirroring anything. Accepts `--chart-repo`, `--chart-version`, `--with-images`, and the registry transport flags. Aliases: `tree`, `deps` |

### Dry Run

`--dry-run` skips only the pushing. Charts are really pulled, rendered, and
rewritten, images are resolved to their target names, and the charts are packaged,
so the output is the same as a real run minus publication. Combine it with
`--output-dir` to inspect exactly what would be published:

```
output/
├── charts/     # the rewritten chart trees
└── packages/   # the packaged .tgz archives
```

`--output-dir` also works without `--dry-run`, and a directory given this way is
never deleted. Without it, a temporary directory is used and removed afterwards.

### Failure Handling

A single unavailable image does not cost a whole run. Images are all attempted
and their failures reported together, and a chart that fails does not stop the
charts after it. The run ends with a summary and a non-zero exit status listing
everything that failed.

Failures are reported in terms of what could not be done and what to try, rather
than by quoting the tool that failed:

```
Error: chart cortex:2.1.0 was not published, because in its subchart memcached,
1 of 3 images could not be copied:
  - docker.io/bitnami/bitnami-shell:11-debian-11-r95: access was denied. The
    image may have been withdrawn upstream, or it is private. If it is private,
    log in with: docker login docker.io

Re-run with --log-level debug to see the full output from helm and skopeo.
```

The output of helm, skopeo and docker is recorded at debug level, together with
the exact command that produced it, so `--log-level debug` shows everything
without that detail crowding a normal run.

### Charts that need values to render

Confirming tags means rendering the chart, and some charts refuse to render until
they are given values. LMMTFY warns when that happens, because it is exactly when
a tag can come out wrong, and `--render-set` and `--render-values` supply what the
chart needs:

```bash
lmmtfy --chart kcp --chart-repo https://kcp-dev.github.io/helm-charts \
       --chart-registry oci://my-registry.com/helm-charts \
       --container-registry my-registry.com/mirrors \
       --render-set externalHostname=example.com
```

```yaml
options:
  renderSet:
    - externalHostname=example.com
  renderValues:
    - ./values-for-render.yaml
```

These values only make rendering possible; they do not change what is mirrored
beyond the tags they reveal. Without them, a chart whose template builds its tag
as `v` plus the appVersion would be mirrored as the appVersion alone, and the copy
would fail because no such tag exists.

A chart is only published once every image it references has been mirrored.
Publishing it otherwise would produce a chart pointing at images that are not in
the target registry, which fails at install time instead — later, and further
from the cause. Images that did mirror successfully are still copied, so a rerun
after the cause is fixed has less to do.

Two consequences worth knowing. In `recursive` mode a dependency is published
before the parent that needs it, so if the parent later fails, the dependency
remains published on its own. And an image withdrawn upstream cannot be mirrored
at all: Bitnami's move of its legacy images off Docker Hub, for instance, makes
older charts referencing `bitnami/bitnami-shell` unmirrorable until the chart is
updated or the image is sourced elsewhere.

## Development

### Building

```bash
# Install dependencies
make deps

# Build binary
make build

# Build for multiple platforms
make build-all

# Run tests
make test

# Run go vet and staticcheck
make lint

# Format sources
make fmt

# Clean build artifacts
make clean
```

### Project Structure

```
lmmtfy/
├── cmd/                    # CLI commands
├── pkg/
│   ├── config/            # Configuration handling
│   ├── diag/              # Turns tool failures into actionable explanations
│   ├── helm/              # Chart pulling, dependencies, packaging, pushing
│   ├── image/             # Image parsing, detection and mirroring
│   ├── mirror/            # Main mirroring orchestrator
│   ├── registry/          # Per-registry transport settings
│   ├── runner/            # External command execution, and its test double
│   ├── tree/              # The dependency tree model and its rendering
│   └── yamledit/          # In-place YAML edits that preserve formatting
├── .github/workflows/     # CI/CD workflows
├── main.go               # Application entry point
├── config.yaml           # Sample configuration
└── Makefile              # Build automation
```

Charts and values files are edited by locating the individual scalars to change
and splicing them into the original text, rather than by re-serializing the
document. Re-serializing would reindent files and drop blank lines, and would
silently discard any Chart.yaml field the tool does not model.

## Dependency Trees

### After a run

A run ends by printing what it touched, so the whole thing can be taken in at a
glance. Charts nest under the charts that depend on them, and images under the
chart that references them:

```
Mirrored 3 charts and 6 images:

Images requested on their own:
└── [image] velero/velero:v1.13.0 → my-registry.com/mirrors/velero:v1.13.0

[chart] cortex 2.1.0 → oci://my-registry.com/helm-charts (mirrored)
├── [chart] memcached 6.3.12 (bundled into parent)
│   ├── [chart] common 2.2.4 (bundled into parent)
│   └── [image] quay.io/.../memcached:1.6.19-debian-11-r0 → my-registry.com/mirrors/memcached:1.6.19-debian-11-r0
├── [image] docker.io/library/nginx:1.23 → my-registry.com/mirrors/nginx:1.23
└── [image] quay.io/cortexproject/cortex:v1.14.1 → my-registry.com/mirrors/cortex:v1.14.1
```

Anything that failed is marked in place, so a partial run shows exactly what is
missing rather than only that something is:

```
Attempted 1 chart and 2 images:

[chart] bad 1.0.0 (failed: 1 of 2 images could not be copied)
├── [image] docker.io/bitnami/bitnami-shell:11-debian-11-r95 (failed)
└── [image] docker.io/library/alpine:3.19 → my-registry.com/mirrors/alpine:3.19

1 image could not be copied, and 1 chart not published.
```

The summary goes to standard output while progress goes to the log, so it can be
captured on its own:

```bash
lmmtfy --config config.yaml > mirrored.txt
```

### Before a run

`dependency-tree` reports the same structure without mirroring anything, so a
chart can be sized up first. It needs no target registry:

```bash
# Structure only
lmmtfy dependency-tree oci://quay.io/kubermatic-mirror/helm-charts/cortex \
       --chart-version 2.1.0

# With the images each chart references
lmmtfy dependency-tree prometheus \
       --chart-repo https://prometheus-community.github.io/helm-charts \
       --chart-version 25.8.0 --with-images
```

```
prometheus 25.8.0: 4 dependencies, 8 images

[chart] prometheus 25.8.0
├── [chart] alertmanager 1.7.0
│   ├── [image] quay.io/prometheus-operator/prometheus-config-reloader:v0.67.0
│   └── [image] quay.io/prometheus/alertmanager:v0.26.0
├── [chart] kube-state-metrics 5.15.2
│   ├── [image] quay.io/brancz/kube-rbac-proxy:v0.14.0
│   └── [image] registry.k8s.io/kube-state-metrics/kube-state-metrics:v2.10.1
├── [chart] prometheus-node-exporter 4.24.0
│   ├── [image] quay.io/brancz/kube-rbac-proxy:v0.15.0
│   └── [image] quay.io/prometheus/node-exporter:v1.7.0
├── [chart] prometheus-pushgateway 2.4.2
│   └── [image] quay.io/prometheus/pushgateway:v1.6.2
├── [image] quay.io/prometheus-operator/prometheus-config-reloader:v0.67.0
└── [image] quay.io/prometheus/prometheus:v2.48.0
```

`tree` and `deps` are accepted as shorthands. A dependency declared in
Chart.yaml but not vendored under `charts/` is marked as such, since it is
fetched at install time rather than travelling with the chart. Image counts are
of distinct images: one referenced by several charts is copied once, so it counts
once.

Downloaded charts are removed afterwards unless `--output-dir` names somewhere to
keep them.

## Examples

### Mirror Prometheus Stack

```yaml
charts:
  - name: kube-prometheus-stack
    repository: https://prometheus-community.github.io/helm-charts
    versions: ["55.5.0"]

target:
  containerRegistry: my-registry.com/mirrors
  chartRegistry: oci://my-registry.com/helm-charts
```

### Mirror Multiple Chart Versions

```yaml
charts:
  - name: ingress-nginx
    repository: https://kubernetes.github.io/ingress-nginx
    versions: ["4.8.2", "4.8.3", "4.9.0"]

target:
  containerRegistry: my-registry.com/mirrors
  chartRegistry: oci://my-registry.com/helm-charts
```

## Authentication

Ensure you're authenticated to both source and target registries:

```bash
# Docker Hub
docker login

# Private registries
docker login my-registry.com

# Helm OCI registries
helm registry login my-registry.com

# Skopeo, when its credentials differ from Docker's
skopeo login my-registry.com
```

Both the source and the target registries must be authenticated, since mirroring
reads from one and writes to the other.

## Contributing

1. Fork the repository
2. Create a feature branch
3. Make your changes
4. Add tests
5. Submit a pull request

## License

This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.
