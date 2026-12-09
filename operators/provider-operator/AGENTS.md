## Repository Description
- `provider-operator` is meant to reconcile `Provider` resources (API group `providers.platform-mesh.io`, types in `go.platform-mesh.io/apis/providers/v1alpha1`).
- `Provider` lives in kcp and is watched through the providers APIExport. Its reconciler creates the provider's workspace under `root:providers` and a kubeconfig scoped to that workspace.
- This is a Go operator built around [controller-runtime](https://github.com/kubernetes-sigs/controller-runtime), [multicluster-runtime](https://github.com/kubernetes-sigs/multicluster-runtime), and [multicluster-provider](https://github.com/kcp-dev/multicluster-provider).
- Read the org-wide [AGENTS.md](https://github.com/platform-mesh/.github/blob/main/AGENTS.md) for general conventions.

## Status
- The operator registers no controllers yet. The `Provider` controller still lives only in `platform-mesh-operator` (`internal/controller/providers`, `pkg/subroutines/providers`).
- `ManagedProvider` is not reconciled here, and the API is going away. `platform-mesh-operator` keeps reconciling ManagedProviders.
- No profile installs this operator yet; Tilt deploys it with `--with=provider-operator`.

## Core Principles
- Keep changes small and local. Provider onboarding spans kcp workspaces, ServiceAccounts and credentials in other teams' workspaces.
- Verify behavior before finishing. Start with focused tests, then broader validation if needed.
- Keep this file focused on agent execution and repository-specific constraints.

## Project Structure
- `main.go`: entry point, calls `cmd.Execute()`.
- `cmd`: cobra root command, common flags and the `operator` subcommand that wires the manager.
- `internal/config`: operator configuration and its flags (`--kcp-*`).
- `config`: kustomize manifests for local use (manager, leader election and metrics RBAC). `config/crd` holds the generated providers.platform-mesh.io CRDs served from kcp (not ManagedProvider), the input of apigen. Production deploys through the Helm chart in `charts/provider-operator`.

## Architecture
This is not a plain single-cluster controller-runtime operator.

### Runtime model
- `cmd/operator.go` creates an `mcmanager.Manager` from `sigs.k8s.io/multicluster-runtime` with the `multi` provider.
- Every controller sets `WithEngageWithLocalCluster` and/or `WithEngageWithProviderClusters` in `For()`, so it only receives events from the clusters it is meant for.

## Commands
Run from this directory:
- `task fmt`: format Go code.
- `task lint`: run formatting plus golangci-lint with the root `.golangci.yaml`.
- `task test`: run unit tests.
- `task cover`: run tests with coverage output.
- `task build`: compile all packages.
- `task generate`: generates the providers.platform-mesh.io CRDs into `config/crd` and, with apigen, the APIExport and APIResourceSchemas into `apis/static-assets/resources/provider-operator`, then copies the permission claims of the deployed export (`apis/static-assets/components/provider-operator/manifests/01-platform-mesh-system/apiexport-providers.platform-mesh.io.yaml`) into the generated one. The deployed export and schemas in `apis/static-assets/components/provider-operator/manifests/` are curated by hand from that output.
- `task docker-build`: build the image (build context is the repository root).

Run from the repository root:
- `task verify-provider-operator`: lint, `go.mod` tidiness and license headers, as CI runs them.

## Code Conventions
- Keep controller wiring in the controller package.
- Add or update `_test.go` files together with behavior changes.
- Keep logging structured and never log kubeconfigs, tokens or other secret contents.
- Require published versions of `go.platform-mesh.io/apis` and `golang-commons` in `go.mod`, with local `replace` directives for development.

## Do Not
- Edit generated files by hand.
- Reuse `platform-mesh-operator`'s leader election ID; both operators run in the same namespace.
- Treat changes to provider workspaces or scoped kubeconfigs as low-risk local-only changes.

## Hard Boundaries
- Do not invent new local workflows when a `task` target already exists.
- Ask before changing the `providers.platform-mesh.io` API contract; providers and other operators depend on it.

## Human-Facing Guidance
- Use `README.md` for local setup and rough architecture context.
- Use `CONTRIBUTING.md` for contribution process, DCO, and broader developer workflow expectations.
