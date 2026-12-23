> [!WARNING]
> This operator is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# marketplace-operator

Writes the RBAC that the `Policy` resources of the marketplace (`marketplace.platform-mesh.io`) ask for into the workspaces of providers. It holds one controller, started with `marketplace-operator controller`.

## Policies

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
| `administration.marketplace.platform-mesh.io` | the org | to write `Policy` resources |
| `tenancy.marketplace.platform-mesh.io` | every workspace a policy should cover | the controller reads the workspace's path and ID from its `LogicalCluster` |
| `providers.marketplace.platform-mesh.io` | the provider | the controller may write ClusterRoles and ClusterRoleBindings there |

What to expect:

- A policy reaches only workspaces at or below the workspace that holds it.
- A workspace that does not bind the tenancy export is not covered.
- The `Ready` condition of a Policy has the reason `Applied`, `NoWorkspaces` (no subject names a covered workspace) or `ApplyFailed` (the message names the object that could not be written).
- After a Policy is deleted its RBAC is removed. APIBindings that exist stay bound; new ones are refused unless another policy allows them.

## Layout

`internal/policy` computes and applies the RBAC, `app` builds the manager and is the only package meant for import, `cmd` holds the `controller` command.

The integration tests in the root module start the controller through `app`. The module therefore must not build against the kcp fork of Kubernetes, which the root module does not use.

## Running locally

```bash
go run ./main.go controller --kubeconfig=.secret/controller.kubeconfig
```

`--kubeconfig` points at `root:platform-mesh-system`, the workspace that holds the three APIExports.

The chart is [charts/marketplace-operator](../../charts/marketplace-operator). Tilt deploys it with the `api` group. platform-mesh-operator creates the kubeconfig Secret the chart mounts (`marketplace-controller-kubeconfig`), but does not install the chart: the operator is not a service of the `PlatformMesh` resource yet.

## Development

```bash
task test
task lint
```

From the repository root:

```bash
task verify-marketplace-operator   # lint, go mod tidy check, boilerplate
task images-marketplace-operator
```

Tests against kcp live in the root module, see [tests/README.md](../../tests/README.md): `tests/integration/marketplace` runs the controller against a sharded kcp in Docker, `tests/e2e/marketplace` binds as a user against a deployed Platform Mesh.
