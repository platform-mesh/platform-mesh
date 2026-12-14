> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# Platform Mesh

[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/platform-mesh/platform-mesh/badge)](https://scorecard.dev/viewer/?uri=github.com/platform-mesh/platform-mesh)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/12932/badge)](https://www.bestpractices.dev/projects/12932)
[![REUSE status](https://api.reuse.software/badge/github.com/platform-mesh/platform-mesh)](https://api.reuse.software/info/github.com/platform-mesh/platform-mesh)

## Description

Platform Mesh is an open, multi-tenant developer platform built on [kcp](https://github.com/kcp-dev/kcp). It provides account-based tenancy, relationship-based authorization (ReBAC via [OpenFGA](https://openfga.dev/)), and UI extensibility on top of a Kubernetes-like control plane.

This repository is the Platform Mesh **monorepo**: it consolidates the shared libraries, operators, services, and tooling that make up the platform. Each component is its own Go module, linked to shared in-repo libraries through local `replace` directives in its `go.mod`. The Helm charts (`charts/`), the OCM component definitions (`ocm/`) and the installation guide (`installation/`) live here as well.

## Components

### Libraries

| Module | Description |
|--------|-------------|
| [apis](apis) | Shared CRD Go types, deepcopy, and scheme for the `*.platform-mesh.io` API groups. |
| [golang-commons](golang-commons) | Reusable Go libraries (JWT, context, error handling, logging, controllers) shared across components. |
| [subroutines](subroutines) | Lifecycle engine for Kubernetes/kcp controllers with Result-based flow control, conditions, and observability. |
| [golang-commons/virtual-workspaces](golang-commons/virtual-workspaces) | Server code shared by the kcp virtual workspaces (bootstrap, authentication, path resolution, storage). A module of its own, because it builds against the kcp fork of Kubernetes. |

### Operators

| Operator | Description |
|----------|-------------|
| [account-operator](operators/account-operator) | Manages the core `Account` grouping resource and its owned namespace. |
| [backup-operator](operators/backup-operator) | Backs up and restores the kcp etcd (through etcd-druid) and the kcp certificates and secrets. |
| [access-virtual-workspace](operators/account-operator/virtual-workspace) | kcp virtual workspace answering which accounts (workspaces) a user can access (`SelfClusterAccessReview`), from OpenFGA or kcp RBAC. |
| [extension-manager-operator](operators/extension-manager-operator) | Lifecycle management of `ContentConfiguration` resources for Micro Frontends. |
| [extension-manager-virtual-workspace](operators/extension-manager-operator/virtual-workspace) | kcp virtual workspace serving the `ContentConfiguration` resources that apply to a workspace. |
| [pm-authentication-operator](operators/pm-authentication-operator) | Turns the OIDC information an identity provider publishes for an organization into kcp authentication configuration. Provider-neutral. |
| [pm-keycloak-operator](operators/pm-keycloak-operator) | Manages the Keycloak identity provider: realms and OIDC clients (`IdentityProviderConfiguration`), user invites (`Invite`). Publishes each organization's realm for the pm-authentication-operator. |
| [pm-openfga-operator](operators/pm-openfga-operator) | Manages OpenFGA authorization: stores, authorization models, tuples (`Store`, `AuthorizationModel`) and provider access to organizations (`APIExportPolicy`). |
| [provider-operator](operators/provider-operator) | Onboards providers: for each `Provider` a workspace under `root:providers` and a scoped kubeconfig for it. |
| [terminal-controller-manager](operators/terminal-controller-manager) | Manages browser-based terminal sessions (ephemeral pods) to kcp workspaces. |

### Services

| Service | Description |
|---------|-------------|
| [iam-service](services/iam-service) | GraphQL API for user and role management, driving OpenFGA and the identity provider (Keycloak). |
| [marketplace](services/marketplace) | kcp virtual workspace serving `MarketplaceEntry` resources to the marketplace UI. |
| [pm-openfga-authz-webhook](services/pm-openfga-authz-webhook) | kcp authorization webhook backed by OpenFGA (ReBAC). |
| [kubernetes-graphql-gateway](services/kubernetes-graphql-gateway) | Exposes Kubernetes resources as a GraphQL API for UIs and tools. |

## Getting started

Each module can be built and tested on its own, or through the repository-root [Taskfile](Taskfile.yaml), which fans out to every component:

```sh
task build      # build all components
task test       # test all components
task lint       # lint all components
task verify     # lint + test
```

Target a single component with the `<target>-<component>` pattern:

```sh
task build-iam-service
task test-account-operator
task images-iam-service VERSION=v0.1.0 PUSH=false
```

Local `replace` directives in each `go.mod` link the shared `apis`, `golang-commons`, `subroutines` and `golang-commons/virtual-workspaces` modules, so cross-module changes resolve against local source during development. These replacements do not affect external consumers.

### Tests

There are three tiers. Unit tests live next to the code; everything that needs a control plane lives under [`tests`](tests) in the root module (see [tests/README.md](tests/README.md)):

```sh
task test                # unit tests of every component (no kcp, no cluster)
task test-integration    # tests/integration: components in-process against a kcp in Docker
task tests:integration PKG=./integration/security/...   # one integration area
task test-e2e            # tests/e2e: Go suites, then the Playwright portal suite, against a deployed stack (KUBECONFIG)
```

```
tests/
  framework/    shared helpers: the kcp in Docker, fixtures, managers, waits, scheme
  integration/  one package per area (account, security, resourcebroker, ...)
  e2e/          platform-mesh-operator (Go, against Tilt), portal (Playwright)
```

## Development

For the development loop, [Tilt](https://tilt.dev) replaces the OCM/Flux delivery pipeline: the kind installation from the [installation guide](https://platform-mesh.github.io/main/how-to-guides/install-platform-mesh) is rendered straight from [`charts/`](charts), and the operators and services you are working on are compiled on the host and hot-reloaded into their pods in seconds.

`helm` needs to be authenticated with ghcr.io to pull the charts:

```sh
helm registry login ghcr.io --username "<github-user>"
```

Then bring up the kind cluster and tilt:

```sh
task tilt:up  # brings up tilt with a webinterface
task tilt:ci  # bring up tilt until all resources are green, then exits
task tilt:e2e # runs the tests/e2e Go suites, then the portal e2e tests, against a tilt PM instance brought up by tilt:ci
```

`task tilt:up` runs everything except the fixtures of the e2e suites (the HTTPBin provider and a second kcp shard); `task tilt:ci` includes them, as does `task tilt:up -- full`. Locally it also adds the optional kcp access and MCP virtual workspaces (the `vw` group), which CI does not run. To run only the part you work on, name groups or components; whatever they need comes along:

```sh
task tilt:up -- core                # kcp, platform-mesh-operator, PlatformMesh, account-operator
task tilt:up -- core iam-service    # groups and single components mix
task tilt:up -- --without=keycloak  # everything except Keycloak and what depends on it
task tilt:up -- --with=dex          # Dex instead of Keycloak: one issuer for all organizations
task tilt:help                      # all groups and options
```

Every component declares itself in its own `Tiltfile`: next to its code (`operators/<name>/Tiltfile`, `services/<name>/Tiltfile`), or under [`contrib/tilt/components/`](contrib/tilt/components) when it has no source here. A declaration names what the component needs, how it runs and when it is ready; [`contrib/tilt/lib/component.Tiltfile`](contrib/tilt/lib/component.Tiltfile) does the rest, and [`contrib/tilt/groups.Tiltfile`](contrib/tilt/groups.Tiltfile) defines the groups.

Everything is addressed as `<name>.pm.<node-ip>.sslip.io:31000`; `platformmesh-ready` turning green means the installation is usable. Chart changes are picked up live, service values combine the operator chart's [defaults](charts/platform-mesh-operator/values.yaml) and the bundled [kind overrides](charts/platform-mesh-operator/files/kind-values.yaml).
See [service configuration](charts/platform-mesh-operator/README.md#service-configuration) and [upgrade guidance](charts/platform-mesh-operator/README.md#profile-lifecycle).

### Validating manifests without deploying

```sh
tilt alpha tiltfile-result -f contrib/tilt/Tiltfile
```

## Releasing

Platform Mesh has one version, `vYY.MM.P` (CalVer: `v26.10.0` is the October 2026 release). Tagging it builds every component image and chart from that commit, publishes the signed OCM component graph and creates a GitHub release; patch releases are tags on `release-YY.MM` branches, backports are plain cherry-picks. See [docs/release/process.md](docs/release/process.md) and [RFC 015](https://github.com/platform-mesh/architecture/blob/main/rfc/015-versioning.md).

## Requirements

Building Platform Mesh requires an installation of Go. Checkout each module's `go.mod` for the required Go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file in this repository for instructions on how to contribute to Platform Mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

## Licensing

Please see our [LICENSE](LICENSE) for copyright and license information. Detailed information including third-party components and their licensing/copyright information is available via the [REUSE tool](https://api.reuse.software/info/github.com/platform-mesh/platform-mesh).

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
