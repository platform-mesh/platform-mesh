## Repository Description
- `provider-operator` reconciles `Provider` resources (API group `providers.platform-mesh.io`, types in `go.platform-mesh.io/apis/providers/v1alpha1`).
- `Provider` lives in kcp and is watched through the providers APIExport. Its reconciler creates the provider's workspace under `root:providers` and a kubeconfig scoped to that workspace, written into the user's workspace.
- This is a Go operator built on [multicluster-runtime](https://github.com/kubernetes-sigs/multicluster-runtime) with the `apiexport` provider of [multicluster-provider](https://github.com/kcp-dev/multicluster-provider). It does not use the `go.platform-mesh.io/subroutines` lifecycle.
- Read the org-wide [AGENTS.md](https://github.com/platform-mesh/.github/blob/main/AGENTS.md) for general conventions.

## Status
- `ManagedProvider` is not reconciled here, and the API is going away. platform-mesh-operator keeps reconciling ManagedProviders, also where this operator runs.
- platform-mesh-operator installs this operator as the `provider-operator` service (`spec.services`). It still has its legacy Provider controller, off by default (`--controllers-provider-enabled`). Never run both against the same kcp: both would reconcile every Provider. To go back to the legacy controller, disable the service and start platform-mesh-operator with `--controllers-provider-enabled=true`; with Tilt, `--without=provider-operator` does both.
- `Provider.status.phase` is set from the conditions (`Pending`, `ProvisioningWorkspace`, `ProvisioningKubeconfig`, `Ready`, `Deleting`), with the values platform-mesh-operator used.

## Core Principles
- Keep changes small and local. Provider onboarding spans kcp workspaces, ServiceAccounts and credentials in other teams' workspaces.
- Verify behavior before finishing. Start with focused tests, then broader validation if needed.
- Keep this file focused on agent execution and repository-specific constraints.

## Project Structure
- `main.go`: entry point, calls `cmd.Execute()`.
- `cmd`: cobra root command and the `operator` subcommand: flags, logging, signals, tracing, loading `--kcp-kubeconfig`; then it calls `pkg/app.Run`.
- `pkg/app`: the wiring (scheme, manager, controllers) behind a `Run(ctx, kcpCfg, cfg, Deps)` that takes a rest config. `cmd` and `pm start` (`cmd/pm` at the repository root, which runs the operator in its own process) both go through it; keep process-wide state (signal handlers, logger setup, exits) out of it.
- `pkg/config`: operator flags (`--kcp-kubeconfig`, `--providers-*`, `--provider-kubeconfig-*`, `--controllers-connection-enabled`, `--connection-*`) and the multi-provider naming (`ProvidersProviderName`, `ConnectionsProviderName`, `IsProviderCluster`, `LogicalClusterName`). `ProvidersConfig.Validate` and `ConnectionConfig.Validate` check what `app.Run` needs, without the kubeconfig path.
- `internal/controller/provider`: the Provider controller, laid out like kcp's controllers:
  - `provider_controller.go`: options, `SetupWithManager`, `Reconcile` (read, run the reconcilers on a copy, patch finalizers and status);
  - `provider_reconcile.go`: the ordered list of reconcilers and the loop that runs them;
  - `provider_reconcile_<step>.go`: one step each (`finalizer`, `workspace`, `serviceaccount`, `kubeconfig`, `ready`).
- `internal/controller/connection`: the Connection controller, in the same layout: `finalizer`, `validate`, `satoken` and `delivery` steps deliver the ServiceAccount kubeconfig to the remote providers agent server through its client package (`services/remote-providers-agent-server/client/v1`); on deletion the delivery step sends one DELETE. `connection_httpclient.go` holds the HTTP client for agent servers. The controller only reacts to generation changes, so a step that patches only metadata (the finalizer) requeues itself.
- `config`: kustomize manifests for local use (manager, leader election and metrics RBAC). `config/crd` holds the generated providers.platform-mesh.io CRDs served from kcp (not ManagedProvider), the input of apigen. apigen puts Connection into the generated providers export; `task generate` takes it out again, since Connections have an APIExport of their own, curated by hand in `apis/static-assets/components/provider-operator`. Production deploys through the Helm chart in `charts/provider-operator`.

## Architecture

### Runtime model
- The operator talks to kcp only, through `--kcp-kubeconfig` (an admin kubeconfig for `root:platform-mesh-system`, created by platform-mesh-operator as `provider-operator-kubeconfig`). The cluster it runs in holds only the leader-election lease.
- `pkg/app` creates an `mcmanager.Manager` over a `multi` provider holding one `apiexport` provider per APIExportEndpointSlice: `providers.platform-mesh.io`, and `connections.providers.platform-mesh.io` while the Connection controller is on. Controllers set `WithEngageWithLocalCluster(false)`, `WithEngageWithProviderClusters(true)` and a `WithClusterFilter` on their provider name, and strip the multi-provider prefix (`config.LogicalClusterName`) before using a cluster name as a kcp logical cluster.
- Workspaces outside the APIExport (`root:providers` and the provider workspaces) are reached by path through a `github.com/kcp-dev/multicluster-provider/client` `ClusterClient`, built in `pkg/app` from the kcp base URL (`golang-commons/kcpconfig.Root`).

### Reconciliation model
- `Reconcile` hands the reconcilers the cluster's cached client, which reaches the user's workspace through the APIExport virtual workspace. The operator's view of the user's Secrets is limited by the permission claims, not by avoiding the cache; reads of Secrets cache whatever the `secrets` claim exposes.
- Each reconciler implements `reconcile(ctx, client, provider) (result, error)`, changes the Provider in memory and handles deletion itself. On deletion the reconcilers run in reverse order.
- A reconciler that changes finalizers stops the sequence, so they are persisted before anything outside the workspace is created.
- Status is expressed as conditions (`WorkspaceReady`, `KubeconfigReady`, summarized by `Ready`); the condition types and reasons live in the apis module. `updateReadyCondition` runs after the sequence, even when it stopped or failed.
- Things the operator cannot watch (workspaces in `root:providers`, token expiry) are polled through `RequeueAfter`.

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
- Keep controller wiring in `provider_controller.go` and behavior in the `provider_reconcile_<step>.go` files; add a step as a new reconciler rather than growing an existing one.
- Inject what tests cannot fake with a client (e.g. token minting, the clock) as a function field of the reconciler.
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
