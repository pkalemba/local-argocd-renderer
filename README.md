# Local Argo CD Renderer

A standalone tool that renders Argo CD applications locally without requiring a running Argo CD server. This addresses the common need for debugging and studying potential Kubernetes manifests during development.

**Solves**: The problem described in [argoproj/argo-cd#11722](https://github.com/argoproj/argo-cd/issues/11722) and [argoproj/argo-cd#11129](https://github.com/argoproj/argo-cd/issues/11129) where developers need to render Argo CD applications locally for testing and debugging purposes.

## Problem Statement

When working with large Argo CD installations with frequent chart changes, developers often need to:
- Debug potential manifests before deployment
- Study the rendered Kubernetes resources
- Validate applications locally without server access
- Test changes to Helm charts, Kustomize configurations, or plain manifests

The official Argo CD CLI requires a server connection (`argocd app manifests` fails with "Argo CD server address unspecified"), making local development and testing difficult.

## Features

- **🚀 No Server Required**: Render applications completely offline
- **🎯 Full Source Type Support**: 
  - Helm charts with values, parameters, and custom options
  - Kustomize applications with overlays and patches
  - Plain YAML/JSON manifest directories
- **🧬 ApplicationSets**: Expand an ApplicationSet with the upstream generators and render every Application it produces, with cluster secrets and open pull requests mocked from local YAML
- **📦 OCI**: Render sources packaged as an OCI artifact (`repoURL: oci://…` with a `path`), and generate Applications from the files in one with the `oci` ApplicationSet generator — pulled, or mocked from YAML
- **🔗 Multi-source `$ref`**: Render a chart against value files that live in another of the Application's sources
- **🧭 Cluster capabilities**: Feed `helm template` the destination cluster's Kubernetes version and API versions from a YAML file, so the `.Capabilities` checks in a chart decide the way they would against that cluster
- **🔧 CLI Tool**: Simple command-line interface matching Argo CD patterns
- **📚 Library API**: Go package for integration into other tools

## Installation

### Prerequisites

The renderer drives `helm` and `kustomize` as external commands, exactly as Argo CD's
repo-server does, so what has to be installed depends on the sources being rendered:

| Application source | Needs |
|--------------------|-------|
| Plain manifest directory | nothing beyond the renderer |
| Helm chart | `helm` on `PATH` |
| Kustomize overlay | `kustomize` on `PATH` |

A chart pulled from a Helm repository rather than read out of the checkout also needs
network access, since that is a `helm pull`, and so does an [OCI source](#oci-sources),
which is pulled from its registry. Nothing else reaches the network: there is no Argo CD
server or cluster to talk to.

A missing tool is not detected up front — it surfaces when a source of that kind is
first rendered:

```
Error: error generating manifests for source 1: failed to execute helm template command:
failed running helm: exec: "helm": executable file not found in $PATH
```

The container image below bundles both. For a local install, any reasonably recent
version works; CI and the image pin helm v3.16.4 and kustomize v5.5.0, and the
`devenv.nix` shell in this repository provides both.

### Binary

Pre-built binaries for Linux, macOS and Windows on amd64/arm64 are attached to every
[release](../../releases) as `.tar.gz` archives, alongside a `checksums.txt`. This
resolves the latest version, verifies the download and installs it:

```bash
VERSION=$(curl -fsSL https://api.github.com/repos/pkalemba/local-argocd-renderer/releases/latest \
  | grep -o '"tag_name": *"[^"]*"' | cut -d'"' -f4)
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
BASE="https://github.com/pkalemba/local-argocd-renderer/releases/download/${VERSION}"

curl -fsSLO "${BASE}/local-argocd-renderer_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSLO "${BASE}/checksums.txt"
grep " local-argocd-renderer_${VERSION}_${OS}_${ARCH}.tar.gz$" checksums.txt \
  | sha256sum -c -                            # macOS: shasum -a 256 -c -

tar -xzf "local-argocd-renderer_${VERSION}_${OS}_${ARCH}.tar.gz"
sudo install -m 0755 local-argocd-renderer /usr/local/bin/
local-argocd-renderer --version
```

The archive holds the single binary with its executable bit already set, so unpacking it
anywhere on `PATH` is enough; `/usr/local/bin` is only a convention. The Windows archives
are named the same way and hold `local-argocd-renderer.exe`.

### Container image

A multi-platform image is published to `ghcr.io/pkalemba/local-argocd-renderer`, with
`helm` and `kustomize` already in it:

```bash
docker run --rm -v "$PWD:/repo" ghcr.io/pkalemba/local-argocd-renderer \
  --app examples/directory/app.yaml
```

The working directory in the image is `/repo`, so the repository is mounted there and
every path on the command line is relative to it, the same as running the binary from the
root of the checkout. Tags are `:vX.Y.Z` and `:latest`. The image runs as `nobody`, so
`--output-dir` writing into a bind mount needs a directory that user can write to —
`--user "$(id -u):$(id -g)"` is the usual way to keep the rendered files owned by you.

### From source

```bash
go build ./cmd/local-argocd-renderer     # or: make build
```

Go 1.27 or newer, per `go.mod`. `go install github.com/pkalemba/local-argocd-renderer/cmd/local-argocd-renderer@latest`
does **not** work: `go.mod` carries the `replace` directives Argo CD needs but does not
export, and those are ignored when a module is installed by version rather than built from
a checkout. Clone and build, or take a release binary.

The binary and the image are both produced by the release workflow — see
[Releasing](#releasing).

### Updating

A released binary can replace itself:

```bash
local-argocd-renderer --check-update   # just report
local-argocd-renderer --self-update    # download, verify, replace
```

The asset is checked against the release's `checksums.txt` before anything is written,
and the file mode is preserved. Set `GITHUB_TOKEN` if you run into GitHub's 60
requests/hour anonymous limit; an update costs about three.

This only works on binaries built from a release tag. Builds from source carry a
`git describe` version like `v1.1.0-3-gabc1234`, which semver reads as a *prerelease* of
`v1.1.0` — older than the tag it was built from — so self-updating one would move it
backwards. Those are refused. The same goes for binaries under `/nix/store` or a Homebrew
Cellar, which belong to the package manager that installed them.

### Why the binary is large

Around 75 MB uncompressed. It links Argo CD's rendering libraries, which pull in
`k8s.io/api`, `k8s.io/kubernetes` and `client-go`; `reposerver/repository` alone — the
package the renderer is built on — accounts for 67 MB of that. Everything else in this
repository adds roughly 7 MB, so there is no meaningful trimming to do short of
reimplementing what Argo CD already does. The release assets are compressed instead,
which takes them to about 25 MB.

### Releasing

Releases are cut by [semantic-release](https://semantic-release.gitbook.io) on every
push to `main`. It reads the commits since the last tag, decides whether a release is
warranted and what the version is, then creates the tag and the GitHub release and runs
the same make targets used locally:

| Commit | Result |
|--------|--------|
| `fix: ...` | patch release |
| `feat: ...` | minor release |
| `feat!: ...` or a `BREAKING CHANGE:` footer | major release |
| anything else (`chore`, `docs`, `refactor`, …) | no release |

**Commits on `main` therefore have to follow
[Conventional Commits](https://www.conventionalcommits.org)** — a commit that does not
is simply treated as not release-worthy, so a fix written without the `fix:` prefix
silently never ships.

A release publishes the cross-compiled binaries with their checksums as release assets,
and pushes the multi-platform image to GHCR as `:vX.Y.Z` and `:latest`. There is no tag
trigger: pushing a `v*` tag by hand does nothing, because a second path to publishing
could only disagree with this one. CI builds the image on every pull request but never
pushes it.

> **Note**: the first push creates the GHCR package as **private**. It has to be switched
> to public once, under the repository's Packages settings, before `docker run` works
> without authenticating.

Dependencies are kept up to date by Dependabot (`.github/dependabot.yml`), which writes
conventional commit messages so its merged updates cut patch releases. Argo CD,
gitops-engine and the `k8s.io` modules land in a single `argo-cd-stack` pull request,
labelled `needs-manual-pin-sync`, because go.mod mirrors pins that Argo CD does not export
— those have to be reconciled against the release's own go.mod before merging. Indirect
dependencies are left alone: they are written out by `go mod tidy` but chosen by Argo CD.

> **Note**: the `helm` and `kustomize` versions pinned in the Dockerfile and the CI
> workflow are **not** tracked. They are plain `ARG`/`env` values, and Dependabot has no
> equivalent of Renovate's custom regex managers, so they have to be bumped by hand.

To build from source:

```bash
make build          # binary for the current platform
make dist           # cross-compiled .tar.gz per platform in dist/
make image          # multi-platform container image via docker buildx
make test           # unit and golden tests
```

## Usage

Point the renderer at an Application manifest from the root of the checkout it refers to,
and the rendered objects go to stdout as a YAML stream:

```bash
git clone https://github.com/pkalemba/local-argocd-renderer && cd local-argocd-renderer
local-argocd-renderer --app examples/directory/app.yaml
```

```yaml
# Generated 2 manifests
---
apiVersion: apps/v1
kind: Deployment
metadata:
  labels:
    app.kubernetes.io/instance: directory-app
  name: guestbook-ui
  namespace: default
...
```

Only the manifests go to stdout, so the output pipes into `kubectl apply -f -`, `kubeconform`
or a file as it is. Progress from the Argo CD libraries goes to stderr, and `--quiet`
silences it.

`spec.source.repoURL` and `spec.source.revision` are ignored — `spec.source.path` is
resolved against the local checkout (`--repo-root`, defaulting to the working directory),
so what gets rendered is the state of the files on disk, including uncommitted changes.
That is the whole point of the tool: no server, no cluster, no fetch. The exceptions are
sources that are not in a Git repository to begin with — a Helm chart from a chart
repository, and an [OCI artifact](#oci-sources) — which are pulled.

### CLI

```bash
# ApplicationSets work the same way
local-argocd-renderer --app examples/appset-list/appset.yaml

# Render every Application and ApplicationSet in a tree
# (the OCI example needs its mocked artifacts; unmocked sources are unaffected)
local-argocd-renderer --dir examples/ --oci-artifacts examples/appset-oci/oci-artifacts.yaml

# Render an app living in another checkout
local-argocd-renderer --app ../infra/apps/web.yaml --repo-root ../infra

# Feed the cluster generator with local cluster secrets
local-argocd-renderer --app examples/appset-clusters/appset.yaml \
  --clusters examples/appset-clusters/clusters.yaml

# Feed the pullRequest generator with mocked open pull requests
local-argocd-renderer --app examples/appset-pull-request/appset.yaml \
  --pull-requests examples/appset-pull-request/pull-requests.yaml

# Resolve OCI sources to artifacts described in YAML instead of a registry
local-argocd-renderer --app examples/appset-oci/appset.yaml \
  --oci-artifacts examples/appset-oci/oci-artifacts.yaml

# Tell the charts what the destination cluster supports
local-argocd-renderer --app examples/helm-capabilities/app.yaml \
  --capabilities examples/helm-capabilities/capabilities.yaml

# Split the output into one file per object, grouped per Application
local-argocd-renderer --app examples/appset-list/appset.yaml --output-dir rendered

# Or pipe from stdin
cat examples/directory/app.yaml | local-argocd-renderer --app -

# See what an uncommitted change does to the rendered output
local-argocd-renderer --dir apps/ --quiet > after.yaml
git stash                                   # put the checkout back to HEAD
local-argocd-renderer --dir apps/ --quiet > before.yaml
git stash pop
diff -u before.yaml after.yaml
```

| Flag | Description |
|------|-------------|
| `--app` | Application or ApplicationSet manifest, `-` for stdin |
| `--dir` | Directory to scan recursively instead of naming a single manifest |
| `--repo-root` | Root of the checkout that `spec.source.path` is resolved against, defaulting to the working directory |
| `--clusters` | File or directory with Argo CD cluster secrets for the cluster generator |
| `--pull-requests` | File or directory listing the open pull requests for the pullRequest generator |
| `--include-applications` | Also emit the Application resources themselves |
| `--include-tests` | Keep the test hooks Helm charts ship, which are dropped by default |
| `--oci-artifacts` | File or directory listing [OCI artifacts](#mocking-artifacts) that OCI sources and `oci` generators read instead of pulling them |
| `--oci-plain-http` | Pull [OCI sources](#oci-sources) over plain HTTP, for a local registry |
| `--output-dir` | Write `<dir>/<application>/<kind>-<name>.yaml` instead of printing to stdout |
| `--quiet` | Suppress progress output on stderr, including the Argo CD libraries'. Warnings and errors still come through |
| `--version` | Print the version and exit |
| `--check-update` | Report whether a newer release exists, without installing it |
| `--self-update` | Replace this binary with the latest release |

Exactly one of `--app` and `--dir` is required.

### Scanning a directory

`--dir` walks the directory for `.yaml` and `.yml` files, renders every Application and
ApplicationSet it finds — including several per file, separated by `---` — and ignores
documents of any other kind, so a tree of mixed manifests can be pointed at directly.
Hidden directories are skipped. Files are rendered in sorted order, so the same tree
always produces the same output.

Naming a single manifest with `--app` is stricter: a document that is neither an
Application nor an ApplicationSet is an error there, because the file was named
explicitly.

### Chart tests

Charts commonly ship test hooks — a Pod annotated `helm.sh/hook: test` — and
`helm template` renders them like any other manifest. They are dropped by default here,
because they are not part of what the cluster runs and are noise in a diff.

That is the same as setting Argo CD's per-source switch on every Application:

```yaml
spec:
  source:
    helm:
      skipTests: true
```

`--include-tests` hands the decision back to the manifests: the hooks are rendered
unless a source asks for them to be skipped with the field above.

```bash
./local-argocd-renderer --dir apps/ --include-tests
```

Non-Helm sources are unaffected either way — the tests are only skipped once a source has
been identified as Helm, because in Argo CD's model a non-empty `helm:` block is itself
what marks a source as a chart.

### Cluster capabilities

Charts branch on what the destination cluster supports:

```yaml
{{- if .Capabilities.APIVersions.Has "monitoring.coreos.com/v1" }}
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
{{- end }}
```

Argo CD answers those checks from the cluster the Application is destined for. There is
no cluster here, so `helm template` falls back to its own defaults: the Kubernetes
version the helm binary was built against, and the API versions of a bare cluster. Every
`ServiceMonitor`, `Certificate` and `IngressRoute` a chart guards that way then silently
disappears from the output — which is exactly the part of a diff worth looking at.

`--capabilities` points at a YAML file describing the cluster instead:

```yaml
# capabilities.yaml
kubeVersion: v1.31.4
apiVersions:
  - monitoring.coreos.com/v1
  - monitoring.coreos.com/v1/ServiceMonitor
```

```bash
./local-argocd-renderer --dir apps/ --capabilities capabilities.yaml
```

- `kubeVersion` is the cluster's Kubernetes version, and becomes `helm template
  --kube-version`. It fills in `.Capabilities.KubeVersion`, from which Helm derives
  `.Major` and `.Minor`.
- `apiVersions` becomes one `--api-versions` per entry, and fills in
  `.Capabilities.APIVersions`. Helm appends them to the set it knows a cluster always
  has, so only what it cannot guess — the CRDs — has to be listed. A chart may check for
  a `group/version` or for a `group/version/Kind`, and the two are matched literally, so
  a CRD that might be checked for either way is worth listing both ways.

Both keys are optional; the one that is left out keeps Helm's default.

Against a cluster you can reach, the two lists are what `kubectl` reports:

```bash
{
  echo "kubeVersion: $(kubectl version -o json | jq -r .serverVersion.gitVersion)"
  echo "apiVersions:"
  {
    kubectl api-versions
    kubectl api-resources --no-headers --verbs=list | awk 'NF { print $(NF-2) "/" $NF }'
  } | sort -u | sed 's/^/  - /'
} > capabilities.yaml
```

The file describes the cluster, so an Application that pins a version itself keeps
deciding for itself — the same precedence Argo CD applies to what it reads off the
destination cluster:

```yaml
spec:
  source:
    helm:
      kubeVersion: v1.24.0
      apiVersions:
        - monitoring.coreos.com/v1
```

`spec.source.kustomize.kubeVersion` and `spec.source.kustomize.apiVersions` work the same
way, and the file applies to a chart rendered through `kustomize build --enable-helm`
just as it does to a plain Helm source.

A single file covers the whole render. An ApplicationSet that fans out over clusters of
different versions needs one run per cluster, with the matching file.

### Emitting the Applications themselves

`--include-applications` puts the Application resource ahead of the manifests it renders
to. This is mainly useful for ApplicationSets, where the generated Applications are
resources you would apply in their own right and are otherwise never written down:

```bash
./local-argocd-renderer --dir apps/ --include-applications --output-dir rendered
```

```
rendered/list-one/application-list-one.yaml
rendered/list-one/configmap-one.yaml
rendered/list-two/application-list-two.yaml
rendered/list-two/configmap-two.yaml
```

### Multiple sources and `$ref` values

An Application with several sources can keep a chart in one source and the values it
is rendered with in another. The source holding the values declares a `ref`, and the
chart names it with a `$` prefix in `valueFiles`:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: multi-source-ref-app
spec:
  project: default
  sources:
  # Renders nothing itself; it is here so the chart below can read files out of it.
  - repoURL: https://github.com/myorg/myrepo
    targetRevision: HEAD
    ref: values
  - repoURL: https://github.com/myorg/myrepo
    path: examples/multi-source-ref/input/chart
    targetRevision: HEAD
    helm:
      valueFiles:
      - $values/examples/multi-source-ref/input/values/production.yaml
  destination:
    server: https://kubernetes.default.svc
    namespace: multi-source-ref-namespace
```

The path after `$values` is read from the root of the referenced source, exactly as
Argo CD reads it. A source that declares a `ref` and nothing else renders no manifests
of its own, and a `$name` no source declares is an error rather than a path quietly
resolved against the checkout root.

Argo CD clones each referenced repository; this renders from the one checkout it has,
so a ref source resolves to `--repo-root` whichever `repoURL` it names. Pointing a
source at values that live in a genuinely different repository needs that repository
checked out and rendered on its own.

### OCI sources

Argo CD 3.1 added OCI artifacts as a source type: the manifests live in an image in a
registry rather than in a Git repository, and the source names the image, the tag and a
path inside it:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: guestbook
spec:
  project: default
  source:
    repoURL: oci://ghcr.io/myorg/guestbook-manifests
    targetRevision: 1.4.2      # a tag, a digest (sha256:…) or a semver constraint (^1.4)
    path: overlays/production
  destination:
    server: https://kubernetes.default.svc
    namespace: guestbook
```

Such a source is pulled and unpacked with Argo CD's own OCI client, and the path is then
resolved inside the artifact rather than in `--repo-root`. What is found there is
rendered like anything else — plain manifests, a Kustomize overlay or a Helm chart — and
the usual source options (`helm`, `kustomize`, `directory`) apply. The repo-server's
rules come along with the client: only the default layer media types are accepted, an
artifact must have a single content layer and unpack to no more than 1 GiB, and a symlink
pointing out of the artifact is refused.

Because generated Applications go through the same path, an ApplicationSet can roll a
different version of the artifact out to each target:

```yaml
spec:
  goTemplate: true
  generators:
    - list:
        elements:
          - env: staging
            version: 1.5.0-rc.1
          - env: production
            version: 1.4.2
  template:
    metadata:
      name: guestbook-{{ .env }}
    spec:
      project: default
      source:
        repoURL: oci://ghcr.io/myorg/guestbook-manifests
        targetRevision: '{{ .version }}'
        path: overlays/{{ .env }}
      destination:
        server: https://kubernetes.default.svc
        namespace: '{{ .env }}'
```

A few things differ from a cluster:

- **Credentials** come from what `docker login`, `oras login` (both
  `~/.docker/config.json`, or `$DOCKER_CONFIG`) and `helm registry login` left behind,
  in that order, instead of from an Argo CD repository secret. A registry none of them
  knows is accessed anonymously.
- **Plain HTTP** is off unless `--oci-plain-http` (`TemplateOptions.OCIPlainHTTP`) is
  given — the counterpart of a repository's `insecureOCIForceHttp`, for a registry like
  `docker run -p 5000:5000 registry:2`.
- **Caching**: the tag is looked up on every render, since tags move; the artifact itself
  is kept under `$XDG_CACHE_HOME/local-argocd-renderer` by digest, so it is downloaded
  once. What is unpacked for a render is removed afterwards.

A source that names a `chart` keeps going through `helm pull`, which handles `oci://`
chart registries as before.

#### Mocking artifacts

The way `--clusters` and `--pull-requests` stand in for a cluster and an SCM provider,
`--oci-artifacts` stands in for the registry: it lists artifacts by repository and tag,
with their contents written inline or taken from a directory, and an OCI source that
names one of them is rendered from that instead of being pulled. That makes an
ApplicationSet over OCI sources renderable offline, in CI without registry credentials,
or before the artifact is published at all.

```yaml
# oci-artifacts.yaml
- repoURL: oci://ghcr.io/myorg/guestbook-manifests
  revision: 1.4.2
  files:                      # inline: path inside the artifact -> contents
    envs/production/configmap.yaml: |   # text, or a YAML object written out as YAML
      apiVersion: v1
      kind: ConfigMap
      metadata:
        name: guestbook
      data:
        version: 1.4.2
- repoURL: oci://ghcr.io/myorg/guestbook-manifests
  revision: 1.5.0
  path: artifacts/1.5.0       # a directory, relative to this file
```

```bash
local-argocd-renderer --app examples/appset-oci/appset.yaml \
  --oci-artifacts examples/appset-oci/oci-artifacts.yaml
```

The file can also be a directory of such files, and each document is a list. An entry
has `repoURL` and exactly one of `files` and `path`; unknown fields are an error.
`targetRevision` is matched the way the registry would match it:

- an entry whose `revision` is exactly the `targetRevision` wins;
- a semver constraint (`~1.4`, `^1.0`) picks the highest mocked revision satisfying it;
- an entry without `revision` stands for every other revision of that repository.

A repository with entries but none matching is an error, listing the revisions that are
mocked. A repository with no entries at all is pulled from its registry as usual, so a
mock file can cover only the artifacts that are not published yet. Inline files are
written to a temporary directory for the render and removed afterwards; everything
after that — `path` inside the artifact, the Helm/Kustomize/directory options — is the
same as for a pulled artifact.

## Library

```go
import (
    "context"
    "log"

    renderer "github.com/pkalemba/local-argocd-renderer"
)

ctx := context.Background()

// Template accepts both Applications and ApplicationSets and picks the right path
// based on the manifest's kind.
result, err := renderer.Template(ctx, renderer.TemplateOptions{
    ApplicationFile: "my-app.yaml",
    RepoRoot:        ".",
})
if err != nil {
    log.Fatal(err)
}

// Process result.Objects
```

The package lives at the module root and is named `renderer`, hence the named
import above.

`TemplateOptions.HelmCapabilitiesFile` is the library's spelling of `--capabilities`;
`renderer.LoadHelmCapabilities` reads such a file on its own, and
`renderer.HelmCapabilities` documents the format.

`TemplateFromApplication` and `TemplateFromApplicationSet` are available when the
kind is known up front, along with their `...YAML` variants, which take the manifest
as a string. All of them take the same `TemplateOptions`. To only expand an
ApplicationSet into Applications without rendering them, use
`renderer.GenerateApplications`.

> **Note**: this module is meant to be built and run, not imported. Its `go.mod`
> carries the `replace` directives Argo CD needs but does not export (the `k8s.io`
> staging modules among them), and `replace` does not apply to importers, so
> `go get`ting this package will not resolve.

## ApplicationSets

An ApplicationSet is expanded by the upstream ApplicationSet controller code
(`applicationset/controllers/template`), so generator semantics, `goTemplate`,
`templatePatch`, selectors and nested generators behave exactly as they do in a
cluster. Only the places where the controller talks to the outside world are
replaced with local equivalents:

- The Kubernetes reads are served from an in-memory client, seeded with the
  `AppProject` referenced by the template and with the cluster secrets passed via
  `--clusters`.
- The Git generator reads from the local checkout under `RepoRoot` instead of from
  a repo-server, so `repoURL` and `revision` are ignored the same way they are for
  a plain Application.

| Generator | Supported |
|-----------|-----------|
| `list` | ✅ |
| `git` (`directories` and `files`) | ✅ reads the local checkout |
| `clusters` | ✅ reads the cluster secrets given via `--clusters` |
| `pullRequest` | ✅ reads the pull requests listed in `--pull-requests` |
| `oci` (`files` and `directories`) | ✅ reads the artifact, mocked with `--oci-artifacts` or pulled — see [below](#oci-generator) |
| `matrix`, `merge` | ✅ with supported child generators |
| `scmProvider`, `clusterDecisionResource`, `plugin` | ❌ queries a remote service |

Unsupported generators fail with an explicit error rather than being silently
skipped.

### OCI generator

The `oci` generator (Argo CD 3.6+) reads files or directories out of an OCI artifact,
the way the Git generator reads them out of a repository — a build that publishes the image
versions it produced as an artifact, say, and an ApplicationSet that deploys them:

```yaml
generators:
  - matrix:
      generators:
        - clusters:
            selector:
              matchLabels:
                cluster.example.com/family: dev
        - oci:
            repoURL: oci://registry.example.com/builds/backend
            revision: develop
            files:
              - path: versions.yaml
template:
  spec:
    source:
      helm:
        values: |
          image:
            tag: '{{ (index .spec.images "backend").image.tag }}'
```

It is the upstream generator, so its fields — `repoURL`, `revision`, `files` or
`directories` (with `exclude`), `values`, `pathParamPrefix` — and its parameters — a
file's YAML or JSON contents plus `.path.path`, `.path.basename`, `.path.filename` and
so on — are exactly Argo CD's, and inside a `matrix` its fields can be templated from
the sibling generator's parameters (`revision: '{{ .version }}'`). Only the
repo-server it would ask for the files is replaced: file patterns are matched against
the unpacked artifact with the same doublestar globbing (`.` meaning every file).

The artifact comes from `--oci-artifacts` when the repository is listed there, and
from the registry otherwise, as for an [OCI source](#oci-sources). In a mock file, an
inline file can be written as a YAML object rather than as text, which is the natural
way to spell a `versions.yaml`:

```yaml
- repoURL: oci://registry.example.com/builds/backend
  revision: develop
  files:
    versions.yaml:
      spec:
        images:
          backend:
            image:
              registry: registry.example.com/backend/develop
              tag: 1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b
```

```bash
local-argocd-renderer --app examples/appset-oci-generator/appset.yaml \
  --clusters examples/appset-oci-generator/clusters.yaml \
  --oci-artifacts examples/appset-oci-generator/oci-artifacts.yaml
```

Each artifact is resolved once per ApplicationSet, however many clusters a matrix
pairs it with.

### Clusters

The cluster generator does not talk to the Argo CD API: in a cluster it lists the
`Secret`s labelled `argocd.argoproj.io/secret-type: cluster` in the Argo CD
namespace. The same secrets can be handed to the renderer in a local YAML file (or a
directory of them), which is all the generator needs:

```bash
kubectl -n argocd get secret -l argocd.argoproj.io/secret-type=cluster -o yaml > clusters.yaml
local-argocd-renderer --app appset.yaml --clusters clusters.yaml
```

The `kind: List` that `kubectl` wraps a multi-secret export in is unwrapped, and both
`data` and `stringData` are accepted, so the secrets can equally be written by hand as
plain documents — see `examples/appset-clusters/clusters.yaml`. The secret's labels behave as
they do in a cluster: `clusters.selector` matches on them, and they are exposed to
the template as `{{ .metadata.labels.<key> }}` (or `{{metadata.labels.<key>}}`
without `goTemplate`).

`examples/appset-clusters-helm` shows the usual pattern of deriving the Helm values of
each generated Application from the cluster's labels:

```yaml
generators:
  - clusters:
      selector:
        matchExpressions:
          - key: cluster.com/family
            operator: Exists
      values:
        family: '{{ index .metadata.labels "cluster.com/family" }}'
template:
  spec:
    source:
      helm:
        values: |
          {{- $clusterFamily := index .metadata.labels "cluster.com/family" }}
          {{- $internalClusterDomain := index .metadata.labels "cluster.com/internal-domain" }}
          istio-expose:
            family: {{ .values.family }}
            domain:
            {{- if eq $clusterFamily "int" }}
              name: "test.{{ $internalClusterDomain }}"
            {{- end }}
```

Without `--clusters` the generator still reports the `in-cluster` entry, exactly as
it does on a fresh Argo CD install, and the render carries a warning saying so.

### Pull requests

The pull request generator asks an SCM provider (GitHub, GitLab, Gitea, Bitbucket,
Azure DevOps) for the open pull requests of a repository. Locally, those pull
requests are listed in a YAML file (or a directory of them) instead:

```yaml
# pull-requests.yaml
- number: 42
  title: Add a dark mode
  branch: feature/dark_mode
  targetBranch: main
  headSHA: 8f3c1a9d2b7e4f60a1c3e5d7b9f2a4c6e8d0b1a3
  labels: [preview, ui]
  author: alice
- repo: myorg/other-repo   # optional, see below
  number: 7
  branch: feature/elsewhere
  targetBranch: main
  headSHA: bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
```

```bash
local-argocd-renderer --app appset.yaml --pull-requests pull-requests.yaml
```

`number` and `branch` are required; an unknown field is an error rather than an
empty parameter. Everything after the provider call is what the controller does:

- the generator's `filters` (`branchMatch`, `targetBranchMatch`, `titleMatch`) are
  applied by the upstream code;
- the provider's `labels` filter keeps only the pull requests carrying all of them,
  as the GitHub, GitLab, Gitea and Azure DevOps APIs do;
- the parameters are the upstream ones — `number`, `title`, `branch`,
  `branch_slug`, `target_branch`, `target_branch_slug`, `head_sha`,
  `head_short_sha`, `head_short_sha_7`, `author`, `labels` (Go templates only) and
  `values`.

A pull request without `repo` is reported to every pullRequest generator. With
`repo`, only to the generator pointing at that repository, named as `owner/repo` for
GitHub, Gitea and Bitbucket Cloud, `project` for GitLab, `project/repo` for
Bitbucket Server and `organization/project/repo` for Azure DevOps — so one file can
mock several repositories. Tokens, API URLs and GitLab's `pullRequestState` are not
read: every listed pull request counts as open.

The generated Applications usually point `targetRevision` at `{{ .head_sha }}`; like
every revision it is ignored, and the checkout under `--repo-root` is rendered as it
is. `examples/appset-pull-request` shows a preview environment per labelled pull
request. Without `--pull-requests` the generator sees no open pull requests — so a
`--dir` render of a tree holding a preview ApplicationSet still goes through — and
the render carries a warning saying so.

## Examples

The `examples/` directory contains sample applications and ApplicationSets.

## Comparison with Argo CD CLI

| Feature | `argocd app manifests` | `local-argocd-renderer` |
|---------|------------------------|-------------------------|
| Server Required | ❌ Yes | ✅ No |
| Offline Usage | ❌ No | ✅ Yes |
| Local Development | ❌ Limited | ✅ Full |
| CI/CD Friendly | ❌ No | ✅ Yes |
| Setup Complexity | 🟡 Medium | ✅ Simple |

## Limitations

- **Local repositories only**: Remote Git repositories must be cloned first, including the ones a multi-source `$ref` names. OCI sources are the exception, and are pulled; a `$ref` cannot point into one
- **No server-side plugins**: Custom Argo CD plugins are not currently supported
- **Remote ApplicationSet generators**: `scmProvider`, `clusterDecisionResource` and `plugin` query a remote service and are not supported
- **Simplified validation**: Some advanced Argo CD validation rules are not applied
- **No diff capabilities**: Only renders manifests, doesn't compare with cluster state

## License

Apache License 2.0 - see [LICENSE](LICENSE) for details.
