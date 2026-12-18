> [!WARNING]
> This service is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# Platform Mesh marketplace

One image with two commands, both for the API group `marketplace.platform-mesh.io`:

| Command | What it does |
|---|---|
| `marketplace start` | A kcp virtual workspace that serves `MarketplaceEntry` resources to the marketplace UI. |
| `marketplace controller` | Writes the RBAC that `Policy` resources ask for into the workspaces of providers. |

## Virtual workspace

The virtual workspace sits behind the kcp front-proxy at `/services/marketplace`.

A list in a workspace returns one entry per APIExport of every provider: the provider's `ProviderMetadata`, the `APIExport`, and the name of the `APIBinding` in that workspace if the export is bound there. Nothing is stored; entries are computed per request.

`pkg/marketplace` holds the workspace; the virtual workspace API server around it (bootstrap, authentication, authorization, path resolution, storage) comes from the shared library [golang-commons/virtual-workspaces](../../golang-commons/virtual-workspaces). The module builds against the kcp fork of Kubernetes, which `go.mod` selects with `replace` directives for every `k8s.io` module.

## Policy controller

With a `Policy`, an org admin allows workspaces of the org to bind APIExports of providers:

```yaml
apiVersion: marketplace.platform-mesh.io/v1alpha1
kind: Policy
metadata:
  name: engineering
spec:
  subjects:
  - path: root:orgs:acme:*        # acme and every workspace under it; without :* only acme
  rules:
  - verbs: [bind]
    exports:
    - cluster: 2vpfhn1b0qfrwktz   # logical cluster ID of the provider's workspace
      name: storage
```

For every policy and export the controller keeps one ClusterRole and one ClusterRoleBinding in the provider's workspace, both named `marketplace:<ID of the policy's workspace>:<policy>:<export>`:

- The ClusterRole allows `bind` on that one APIExport.
- The ClusterRoleBinding names one group per workspace the subjects cover: `system:kcp:apibinding:cluster:<workspace ID>`. kcp checks this group for the workspace an APIBinding is created in. That check ([kcp-dev/kcp#4638](https://github.com/kcp-dev/kcp/pull/4638)) is in no kcp release up to v0.34.1.

Both carry the label `app.kubernetes.io/managed-by: marketplace`. The controller updates and deletes only objects with that label.

Three APIExports in `root:platform-mesh-system` connect the parties:

| APIExport | Who binds it | Why |
|---|---|---|
| `marketplace.platform-mesh.io` | the org | to write `Policy` resources |
| `tenants.marketplace.platform-mesh.io` | every workspace a policy should cover | the controller reads the workspace's path and ID from its `LogicalCluster` |
| `providers.marketplace.platform-mesh.io` | the provider | the controller may write ClusterRoles and ClusterRoleBindings there |

What to expect:

- A policy reaches only workspaces at or below the workspace that holds it.
- A workspace that does not bind the tenants export is not covered.
- The `Ready` condition of a Policy has the reason `Applied`, `NoWorkspaces` (no subject names a covered workspace) or `ApplyFailed` (the message names the object that could not be written).
- After a Policy is deleted its RBAC is removed. APIBindings that exist stay bound; new ones are refused unless another policy allows them.

The controller is a Go module of its own, [controller](controller): `controller/internal/policy` computes and applies the RBAC, `controller/app` builds the manager and is the only package meant for import. It is separate because the integration tests in the root module start it, and the root module must not build against the kcp fork of Kubernetes.

## Running locally

### Virtual workspace

Generate a serving certificate (with `mkcert` installed and its CA trusted):

```bash
mkcert -cert-file=.secret/apiserver.crt -key-file=.secret/apiserver.key localhost
```

```bash
go run ./main.go start \
  --tls-cert-file=.secret/apiserver.crt \
  --tls-private-key-file=.secret/apiserver.key \
  --secure-port=6443 \
  --bind-address=0.0.0.0 \
  --kubeconfig=.secret/kubeconfig.yaml \
  --authentication-kubeconfig=.secret/authentication.yaml \
  --client-ca-file=.secret/kcp-ca.crt \
  --authentication-skip-lookup \
  --resource-apiexport-endpointslice-name=ui.platform-mesh.io
```

`--kubeconfig` points at the workspace holding the `ui.platform-mesh.io` APIExport; `--server-url` replaces its server with the root of the kcp instance (the URL only, not a cluster) for cluster-aware requests.

### Policy controller

```bash
go run ./main.go controller --kubeconfig=.secret/controller.kubeconfig
```

`--kubeconfig` points at `root:platform-mesh-system`, the workspace that holds the three APIExports. In the chart the controller is off by default (`controller.enabled`).

## Development

```bash
task test       # unit tests of the virtual workspace
task lint
task generate   # CRDs and APIResourceSchemas, after changing apis/marketplace
```

The controller module has its own targets, run from the repository root:

```bash
task test-marketplace-controller
task verify-marketplace-controller   # lint, go mod tidy check, boilerplate
```

Tests against kcp live in the root module, see [tests/README.md](../../tests/README.md): `tests/integration/marketplace` runs the controller against a sharded kcp in Docker, `tests/e2e/marketplace` binds as a user against a deployed Platform Mesh.

The image is built from the repository root: `task images-marketplace`.
