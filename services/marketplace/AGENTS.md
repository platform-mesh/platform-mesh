## Repository Description
- `marketplace` holds two programs in one image: the kcp virtual workspace serving `MarketplaceEntry` resources to the marketplace UI (`marketplace start`), and the policy controller that writes RBAC for `Policy` resources into provider workspaces (`marketplace controller`).
- The virtual workspace is a Go API server built on [kcp](https://github.com/kcp-dev/kcp) and Kubernetes apiserver libraries. The controller is a [controller-runtime](https://github.com/kubernetes-sigs/controller-runtime) and [multicluster-runtime](https://github.com/kubernetes-sigs/multicluster-runtime) controller in a Go module of its own, `controller/`.
- Read the org-wide [AGENTS.md](https://github.com/platform-mesh/.github/blob/main/AGENTS.md) for general conventions.

## Core Principles
- Keep changes small and local. Prefer the simplest change that fixes the real problem.
- Verify the affected path before finishing. Use targeted tests first.
- Prefer the existing `task` targets where available; otherwise use direct Go commands.
- Keep human-facing process details in `CONTRIBUTING.md`; keep this file focused on agent execution.

## Project Structure
- `cmd`: CLI entrypoint; `cmd/start.go` hands the marketplace workspace to the server, `cmd/controller.go` starts the policy controller.
- `controller` (module `go.platform-mesh.io/marketplace/controller`): `internal/policy` computes the RBAC from the Policies (`rbac.go`), applies it (`apply.go`) and sets the conditions (`reconciler.go`); `app` builds the manager (`NewManager`) for `cmd/controller.go` and the integration tests, and is the only package other modules import.
- `apis/marketplace/v1alpha1` (repo root): the `MarketplaceEntry` and `Policy` types.
- `apis/static-assets/kcp/01-platform-mesh-system` (repo root): the three marketplace APIExports, their APIExportEndpointSlices and the Policy schema.
- `tests/integration/marketplace`, `tests/e2e/marketplace` (repo root): the controller against a sharded kcp, and binds by a user against a deployed Platform Mesh.
- `pkg/marketplace`: the virtual workspace (`server.go`) and the storage filter computing the entries (`filter.go`).
- `golang-commons/virtual-workspaces` (repo root, module `go.platform-mesh.io/golang-commons/virtual-workspaces`): the shared virtual workspace API server — `server` (flags, bootstrap), `authentication`, `authorization`, `proxy`, `storage`, `path`, `apidefinition`.
- `pkg/config`: flags of the marketplace workspace.
- `config/crd`, `apis/static-assets/resources/marketplace`: generated resource output.

## Architecture
### Virtual workspace
A kcp virtual workspace server serving one resource, `MarketplaceEntry`.

- `pkg/marketplace/server.go` bootstraps a dynamic virtual workspace from the embedded, generated APIResourceSchema.
- `pkg/marketplace/filter.go` replaces the list: entries are computed per request from ProviderMetadata, APIExports and the APIBindings of the requested workspace.
- The custom authenticator validates bearer tokens by probing the upstream kcp `/version` endpoint for the resolved cluster path; authorization is intentionally lightweight.
- The server packages live in `golang-commons/virtual-workspaces` and are shared with `operators/extension-manager-operator/virtual-workspace` (the contentconfigurations virtual workspace); run both modules' tests after changing them.

### Policy controller
For every Policy and export it keeps one ClusterRole and one ClusterRoleBinding in the provider's workspace. See `README.md` for the objects and their names.

- `controller/app/app.go` builds one manager over three kcp APIExport providers (policies, tenants, providers), joined by multicluster-runtime's multi provider. A workspace that binds two of the exports is seen as two clusters.
- Every event leads to the same request, so one run handles all Policies and no two runs overlap. A run lists all Policies and all LogicalClusters across shards, computes the wanted RBAC (`policy.RBAC`, a pure function) and applies the difference (`policy.Apply`).
- Only objects labelled `app.kubernetes.io/managed-by: marketplace` are ever updated or deleted.
- A Policy has no finalizer. Its RBAC leaves the provider workspace in the run after the delete.
- The subjects are groups `system:kcp:apibinding:cluster:<workspace ID>`, which kcp checks on APIBinding creation from kcp-dev/kcp#4638 on. kcp v0.34.1 and older do not have that check.
- `controller/` must stay free of the kcp fork of Kubernetes: the root module requires it for `tests/integration/marketplace`, and Go ignores the `replace` directives of a dependency. Nothing in it may import `pkg/marketplace`, `golang-commons/virtual-workspaces` or `github.com/kcp-dev/kcp`. `task tidy-check-root` fails when this breaks.
- Commands, from the repository root: `task test-marketplace-controller`, `task verify-marketplace-controller`, `task test-integration PKG=./integration/marketplace/...` (needs Docker).

## Commands
- `go test ./...` — default test command.
- `go test ./... -run <name>` — narrow verification for a specific path.
- `go fmt ./...` — format Go code.
- `task manifests` — regenerate CRDs.
- `task generate` — regenerate API objects and resource output after API changes.
- `go run ./main.go start` — run the virtual workspace server locally.
- `task docker-build` — build the container image.
- `task docker:kind` — build, load, and restart the deployment in kind.

## Code Conventions
- Follow existing package boundaries before adding new abstractions.
- Keep API-server wiring in `cmd` and request-path-specific logic in the corresponding `pkg/*` package.
- The controller uses controller-runtime and multicluster-runtime directly. Do not add the lifecycle subroutines of `golang-commons` to it.
- After changing a `go.mod` here, run `go mod tidy` in `controller/`, in this module, in the repository root and in `cmd/pm`: the last two require these modules.
- Add or update `_test.go` files when changing behavior.
- When editing API types, regenerate derived output instead of hand-editing generated artifacts.
- Treat authentication, authorization, and proxying changes as high-risk; validate carefully.
- Keep logs structured and avoid logging credentials, tokens, or raw auth material.

## Generated Artifacts
- Run `task generate` after changing API types or CRD shape.
- Review changes in `config/crd` and `apis/static-assets/resources/marketplace`.
- Do not mix unrelated manual edits into generated files.

## Do Not
- Edit generated CRD or resource output in `config/crd` or `apis/static-assets/resources/marketplace` without running `task generate`.
- Treat broad authn/authz or proxy changes as routine refactors; verify them explicitly.

## Hard Boundaries
- Do not invent task targets or repo conventions that do not exist here.
- Ask before changing release flow, CI wiring, deployment shape, or Helm integration.
- Be careful with broad authn/authz changes; prefer the narrowest possible fix and explicit verification.

## Human-Facing Guidance
- Use `README.md` for local certificate setup, startup arguments, the Policy example and the objects the controller writes.
- Use `CONTRIBUTING.md` for contribution process, DCO, and broader developer workflow expectations.
