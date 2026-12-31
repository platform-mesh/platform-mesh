# Releasing Platform Mesh

Platform Mesh has one version. A release is a git tag `vYY.MM.P` on this
repository (CalVer: year, month, patch — `v26.10.0` is the October 2026
release, `v26.10.1` its first patch release; the month has no leading zero,
`v27.1.0` is January 2027, since semantic versions forbid it); everything that is built from the repository — every component
image, every Helm chart, every OCM component and the aggregate
`github.com/platform-mesh/platform-mesh` — is built from that commit and
carries that version. There is nothing to prepare before tagging and no
component is released on its own. The reasoning is in
[RFC 015](https://github.com/platform-mesh/architecture/blob/main/rfc/015-versioning.md).

| What | Version | Source |
|---|---|---|
| Component images (account-operator, iam-service, …) | `YY.MM.P` | built from the tagged commit |
| Helm charts and their OCM components | `YY.MM.P` | packaged from the tagged commit (`0.0.0` in git, see below) |
| The aggregate `github.com/platform-mesh/platform-mesh` | `YY.MM.P` | |
| Components from other repositories (portal, iam-ui, marketplace-ui, example-httpbin-operator) | their own | `appVersion` in `charts/<name>/Chart.yaml` |
| Third-party software (kcp, OpenFGA, Traefik, …) | their own | `third_party/<name>/component-constructor.yaml` |
| Go modules other projects import (`apis`, `golang-commons`, `subroutines`) | their own SemVer | git tag `<module>/vX.Y.Z` on demand, nothing is built ([why](#go-modules)) |

## Versions live in tags, not in files

Every `charts/*/Chart.yaml` says `version: 0.0.0`, and the charts of components
built here also `appVersion: 0.0.0`. The real version is passed at build time:
[`hack/release/ocm-build-chart`](../../hack/release/ocm-build-chart/main.go)
runs `helm package --version YY.MM.P` on the chart directory, with
`--app-version vYY.MM.P` where the chart says `0.0.0` (that is the image tag
the chart defaults to). Nothing is copied or rewritten.
Chart dependencies on `common` and the `*-crds` charts are `file://` references
into this directory, pinned to the same version.

## Releasing

### Before tagging

The platform-mesh-operator chart bundles the Sigstore trusted root that keyless
signatures are verified with. An installation whose trusted root is older than
a Sigstore key rotation rejects the releases signed after it, so refresh it
before every release, on `main`, and for a patch release cherry-pick the
change into the release branch:

```sh
task charts:sigstore-trusted-root
git diff charts/platform-mesh-operator/files/sigstore-trusted-root.json
```

Review and merge a change like any other: the file is the trust anchor of the
installation.

### A feature release

1. On `main`, cut a release candidate:

   If you're unsure what to tag, you could run `go run ./hack/release/get-version next` now,
   but usually you know what to tag and can simply go ahead:

   ```sh
   git tag v26.11.0-rc.1 && git push origin v26.11.0-rc.1
   ```

2. Test the candidate: install it as described in the
   [installation guide](https://platform-mesh.github.io/main/how-to-guides/install-platform-mesh) with
   `--set-string ocm.version=26.11.0-rc.1` (and the operator chart at the same
   version). Fixes land on `main`; cut further candidates as needed (`-rc.2`, …).
3. Promote: tag the same version without the `-rc.N`:

   ```sh
   git tag v26.11.0 && git push origin v26.11.0
   ```

4. Afterwards, on `main`: create the release branch:

   ```sh
   git branch release-26.11 v26.11.0 && git push origin release-26.11
   ```

   When to create the branch is a workflow decision, not a technical one. It
   can also be created earlier (then fixes for the release are cherry-picked
   into it) or later (then `main` is in code freeze until the release). See
   RFC 015.

5. Run `task deps:post-release` to update all dependencies. This may
   need manual fixes to the code.

6. Once the release is published, bump the version in the documentation:

   First copy current main as the new documentation:

   ```sh
   # inside platform-mesh.github.io repo
   old_version="26.10.0"
   new_version="26.11.0"
   cp -ar content/docs/main content/docs/v${new_version%.*}
   ```

   Then bump all the versions we are using as examples in our documentation:

   ```sh
   grep -rlF --exclude-dir=upgrading "platform_mesh_version=$old_version" \
       content/docs/main content/docs/v${new_version%.*} \
     | xargs sed -i "/platform_mesh_version=/s/$old_version/$new_version/"
   ```

### A patch release

1. Merge the fixes to `main` first, then cherry-pick them into the release
   branch (via a pull request against `release-YY.MM`; no edits needed).
2. Tag the release branch:

   ```sh
   git checkout release-26.11
   git tag v26.11.1 && git push origin v26.11.1
   ```

3. Once the release is published, bump the version in the documentation:

   ```sh
   # inside platform-mesh.github.io repo
   old_version="26.11.0"
   new_version="26.11.1"
   grep -rlF "platform_mesh_version=$old_version" content/docs \
     | xargs sed -i "/platform_mesh_version=/s/$old_version/$new_version/"
   ```

### What the tag triggers

[`release.yml`](../../.github/workflows/release.yml) calls
[`job-publish.yml`](../../.github/workflows/job-publish.yml) with the version
from the tag:

1. **images** – every component in [`ocm/components.yaml`](../../ocm/components.yaml)
   with an image is built for amd64 and arm64, together with the images under
   `<component>/images/<name>/`, pushed as
   `ghcr.io/platform-mesh/platform-mesh/<image>:vYY.MM.P` (image tags keep the
   `v`, like before; OCM component versions never had one), cosign-signed, its
   SBOMs attested, and published by
   [`hack/release/ocm-build-image`](../../hack/release/ocm-build-image/main.go)
   as the signed OCM component declared in the component's
   `component-constructor.yaml`, `github.com/platform-mesh/images/<component>:YY.MM.P`.
2. **aggregate** – one command per directory, each building the directory's
   `component-constructor.yaml` into `ghcr.io/platform-mesh` and signing what
   it built:
   [`ocm-build-third-party`](../../hack/release/ocm-build-third-party/main.go)
   for every `third_party/<name>/`,
   [`ocm-build-chart`](../../hack/release/ocm-build-chart/main.go) for every
   `charts/<chart>/` (packages the chart at `YY.MM.P`, pushes it to
   `ghcr.io/platform-mesh/helm-charts/<chart>`, then the chart and service
   components), and
   [`ocm-build-aggregate`](../../hack/release/ocm-build-aggregate/main.go)
   for the root constructor (copies etcd-druid from Gardener's registry first).
   Every referenced component must exist: the images from step 1, the
   components from other repositories at their `appVersion`, the third-party
   wrappers. ocm fails on the first missing reference and names it.
3. **verify** – resolves the published graph, checks every signature of this
   version, pulls and templates charts.
4. **trivy** – scans the images and SBOMs.
5. `release.yml` then generates the release notes with
   [`hack/release/release-notes`](../../hack/release/release-notes/main.go)
   and creates the GitHub release with goreleaser
   ([`.goreleaser.yaml`](../../.goreleaser.yaml)), marked as prerelease for
   `-rc.N` tags. The release carries the assets
   `pmctl_YY.MM.P_<os>_<arch>.tar.gz` and `pm_YY.MM.P_<os>_<arch>.tar.gz`
   (linux and darwin, amd64 and arm64; `pm start` runs Platform Mesh as one
   process for development, see [cmd/pm](../../cmd/pm/README.md)) and
   `platform-mesh_YY.MM.P_checksums.txt`.
   `task release-snapshot` builds the same assets into `dist/` without
   publishing anything; `release-assets.yml` runs it on pull requests that
   change the release configuration.
   The notes cover the range from the previous final release to the tag:
   the `release-note` blocks of the merged pull requests, the contributors
   (including the authors in the other repositories), the component,
   other-repository and third-party version tables, the commits of the
   other-repository components whose `appVersion` changed, and the commits
   grouped by component (`ocm/components.yaml`). The notes open with a
   `<!-- flavour text -->` placeholder; replace it when editing the
   release on GitHub. The GitHub API is read with `GH_TOKEN` when set
   (optional; raises the rate limit).

Published versions are immutable. Tagging a version that exists in the
registry already fails; use the next one.

### Optional components

A component marked `optional: true` in
[`ocm/components.yaml`](../../ocm/components.yaml) may be left out of a
build. Today those are `kro-composition-operator`, `resource-broker` and
`terminal-controller-manager`.

A release contains every component, optional ones included. A build leaves
them out when it sets `SKIP_COMPONENTS=<name>[,<name>...]` for the release
commands; the `prerelease` workflow has a `skip-components` input for it.
Then:

- no image is built for the component, and `ocm-build-image` and
  `ocm-build-chart` do nothing for its directories;
- `ocm-build-aggregate` builds the Platform Mesh component without the
  reference to it, so the graph is complete without the component.

An installation from such a build cannot enable the component: its chart and
image are not in the graph. The commands refuse to skip a component that is
not marked optional.

### Prereleases from main

To publish the current `main` without a release, run the
[`prerelease`](../../.github/workflows/prerelease.yml) workflow (Actions →
prerelease → Run workflow). It runs the same `job-publish.yml` with the version
`<next>-dev.<run>.g<sha>`, e.g. `26.11.0-dev.42.g1a2b3c4` (`dev` sorts below
`rc`), and creates no GitHub release. The version is in the run's summary:

Install it like a release ([installation guide](https://platform-mesh.github.io/main/how-to-guides/install-platform-mesh))
with `--set-string ocm.version=26.11.0-dev.42.g1a2b3c4`.

Prerelease versions older than two weeks are deleted by
[`prerelease-cleanup.yml`](../../.github/workflows/prerelease-cleanup.yml).

## Changing things

- **A component or its chart**: just change it. The next release ships it.
  CI runs the chart lint and unit tests; there is no version to bump.
- **A component from another repository** (portal, …): that repository
  releases its image and OCM component `github.com/platform-mesh/images/<name>`
  as before; then bump `appVersion` in `charts/<name>/Chart.yaml` here.
  The release notes compare the repository in the chart's `sources` between
  the two `appVersion` tags. For a repository with several components, such
  as `platform-mesh/ui`, the chart sets the annotation
  `platform-mesh.io/source-tag-prefix` (tags `portal/v0.28.1`) and
  `platform-mesh.io/source-path` (only commits under `apps/portal`).
- **Third-party software**: change the pin in
  `third_party/<name>/component-constructor.yaml` (Renovate proposes these).
  Wrapper components are versioned with the PM version and are immutable like
  everything else.
- **A new component**: see [adding a service](../deployment/adding-a-service.md).
- **A Go module** (`apis`, …): see below.

### Go modules

`apis`, `golang-commons` and `subroutines` are the exception to "one version":
they keep their own SemVer tags (`apis/v0.2.0`), created by hand when a
consumer outside this repository needs a new version. Then
`task bump-deps -- apis v0.2.0` points the in-repo `go.mod` files at it.
Nothing is built or published; a tag is all a Go module release is.

Why they do not get `apis/vYY.MM.P` with every release:

- A release does not need them. Inside this repository every component
  resolves the three modules through local `replace` directives, i.e. from the
  working tree; the versions in the `go.mod` files only matter to external
  consumers.
- Go ties the major version to the import path: anything at v2 or above must
  be imported as `go.platform-mesh.io/apis/v26/...`, so CalVer tags would
  force a new import path for every consumer each January, whether the Go
  API changed or not. Staying on SemVer avoids that.

Consumers who want "the apis that shipped with 26.10.0" look at the
`go.platform-mesh.io/apis` line in any component's `go.mod` at the `v26.10.0`
tag.

## The OCM component graph

```
github.com/platform-mesh/platform-mesh:X.Y.Z
├─ account-operator  → github.com/platform-mesh/account-operator:X.Y.Z
│                        ├─ chart → github.com/platform-mesh/helm-charts/account-operator:X.Y.Z
│                        └─ image → github.com/platform-mesh/images/account-operator:X.Y.Z
├─ portal            → github.com/platform-mesh/portal:X.Y.Z
│                        ├─ chart → .../helm-charts/portal:X.Y.Z
│                        └─ image → .../images/portal:<appVersion>          (built in platform-mesh/ui)
├─ infra             → github.com/platform-mesh/infra:X.Y.Z
│                        ├─ chart → .../helm-charts/infra:X.Y.Z
│                        └─ image → .../images/infra:X.Y.Z                  (third-party images the chart deploys)
├─ kcp               → github.com/kcp-dev/kcp:<X.Y.Z>                       (wrapper around upstream artifacts)
└─ ...
```

The names of the components and of the references are a contract with the
platform-mesh-operator and with everyone installing from our registry; do not
rename them. The graph is declared in constructors next to what they
describe: the aggregate in [`component-constructor.yaml`](../../component-constructor.yaml)
at the repository root, chart and service components in
`charts/<chart>/component-constructor.yaml` (with `charts/<chart>/ocm.yaml`
mapping values of `values.yaml` to variables, see
[`charts/README.md`](../../charts/README.md)), image components in
`operators/<name>/component-constructor.yaml` and
`services/<name>/component-constructor.yaml`, third-party wrappers in
`third_party/<name>/component-constructor.yaml`. ocm expands the `${VAR}`
placeholders from the environment the commands set.

## Tooling

The release commands are Go programs under `hack/release/` (part of the root
module, component `root` in `ocm/components.yaml`). They call `ocm` (the CLI
from [open-component-model/open-component-model](https://github.com/open-component-model/open-component-model))
and `helm` from `PATH`. Their versions are pinned in `tools/Taskfile.yaml`:
`task tools:ocm tools:helm` installs them into `bin/`, which the workflows put
on `PATH`. So one pin serves developers and CI. The remaining shell scripts
(`hack/charts/*.sh`) source `hack/release/tools.sh` and call
`require_tools`, which does the same install; set
`RELEASE_TOOLS_FROM_PATH=true` to use whatever is on `PATH` instead.

## Verifying a release

```sh
ocm get component-version ghcr.io/platform-mesh//github.com/platform-mesh/platform-mesh:26.11.0 --recursive
ocm verify component-version --signature v26.11.platform-mesh.platform-mesh \
  ghcr.io/platform-mesh//github.com/platform-mesh/platform-mesh:26.11.0   # public key in ~/.ocmconfig
helm pull oci://ghcr.io/platform-mesh/helm-charts/account-operator --version 26.11.0
cosign verify ghcr.io/platform-mesh/platform-mesh/account-operator:v26.11.0 \
  --certificate-identity-regexp 'https://github.com/platform-mesh/platform-mesh/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Secrets and configuration

| Where | Name | Purpose |
|---|---|---|
| repository variable | `OCM_SIGNATURE_NAME` | signature name, default `v26.11.platform-mesh.platform-mesh`. One name belongs to one signing key, see [Rotating the signing key](#rotating-the-signing-key). |

Image signing uses keyless cosign (GitHub OIDC); no secret.

### Rotating the signing key

A new signing key needs a new signature name. A component version holds one
signature per name, and the operator chart holds one certificate per name, so
two keys cannot share a name:

- The build also signs the component versions it only references at a fixed
  version (third-party charts, images built by other repositories). They are
  the same from build to build and already carry the signature of the old
  key, which `ocm sign` does not replace.
- Released versions keep the signatures of the key they were built with, and
  installs of them verify with the certificate of that key.

To rotate:

1. Replace the `OCM_SIGNING_PRIVATE_KEY` secret and the `OCM_SIGNING_CERT`
   variable.
2. Pick a new signature name and make it the default of `SIGNATURE` in
   `.github/workflows/job-publish.yml` (or set `OCM_SIGNATURE_NAME`).
3. Add the new signing certificate under that name to
   `charts/platform-mesh-operator/files/ocm-signing-public-cert.yaml`, and
   make the name the default of `ocm.signatureName` in the chart's values.
   Keep the existing entries: older releases are verified with them.

The certificate in the chart is the signing certificate itself, not the CA
that issued it: the signatures are plain RSA signatures without an embedded
certificate chain, so they are verified with the public key of the signing
certificate. The certificate's CN does not have to match the signature name.

## Building the graph locally

The workflows have no logic of their own; it is all in `hack/release/`, so it
can be run from a checkout. The commands take their configuration from the
environment (`PM_VERSION` is required; `OCM_REPO` defaults to
`ghcr.io/platform-mesh`, a `ctf::<path>` value builds into a local archive
instead; `SIGNATURE` signs; the header comment of each `main.go` lists the
rest) and one directory argument where one is needed:

```sh
export PATH=$PWD/bin:$PATH PM_VERSION=26.11.0 OCM_REPO=ctf::/tmp/pm.ctf
go run ./hack/release/ocm-build-third-party third_party/kcp
SKIP_PUSH=true go run ./hack/release/ocm-build-chart charts/account-operator   # SKIP_PUSH: the chart archive is already published
go run ./hack/release/ocm-build-aggregate
ocm get component-version "$OCM_REPO//github.com/platform-mesh/platform-mesh:$PM_VERSION" --recursive
go run ./hack/release/get-version current                                       # what this checkout would be published as
go run ./hack/release/release-notes --start v26.10.2 --end HEAD                 # release notes for a range of commits or version tags
```

A chart's component references the image component at the same version, so a
local build of a chart needs the image component in `OCM_REPO` first
(`ocm-build-image <component dir> <sbom dir>`, with
`<sbom dir>/<image>/sbom-{cyclonedx,spdx}.json`), and the components
published by other repositories (portal, iam-ui, …) exist only in
`ghcr.io/platform-mesh`.
