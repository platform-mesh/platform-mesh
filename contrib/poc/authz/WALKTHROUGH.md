# Authorization modularization PoC walkthrough

Can the account operator and IAM describe the access they need without knowing which backend will enforce it? Follow Alice as she creates an account, shares it with Bob, and later has her initial access revoked.

## 1. The main change

Alice creates the `payments` account under `acme`. The Account object lives in `acme`. Her owner assignment lives **inside `payments`**, the workspace it governs. The account operator, IAM and account owners can all express access through the same resource. The projector translates it into the permissions each backend understands.

```mermaid
flowchart LR
    Producer["Account operator, IAM or account owner"] --> Assignment["RoleAssignment in payments"]
    Assignment --> Projector["authz-controller"]
    Projector --> RBAC["kcp roles and bindings"]
    Projector --> OpenFGA["Organization-store tuples"]
    Projector --> Status["RoleAssignment status"]
```

Each deployment selects one backend. The two implementations let us run the same tests against either of them. **Projection** is the translation shown in the diagram. **Reconciliation** keeps the backend in sync when assignments change or a write needs to be retried.

## 2. Where are the boundaries?

| Interaction                             | What crosses the boundary                                                      |
| --------------------------------------- | ------------------------------------------------------------------------------ |
| Account operator or IAM → authorization | A `RoleAssignment` and its reconciliation status.                              |
| User → kcp                              | A normal API request. kcp evaluates RBAC or calls the product OpenFGA webhook. |
| IAM → kcp                               | A self-access review with the IAM operation, such as `manage_iam_roles`.       |
| Provider → API consumer                 | An `APIExportPolicy` that describes which workspaces may bind the API.         |

The authorization export is published from `root:platform-mesh-system`. Account and organization workspaces bind it by default. Its virtual workspace gives the projector a way to watch assignments across bound workspaces. Each assignment is still stored in the workspace that owns it. [API export](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexport-authorization.platform-mesh.io.yaml) · [Endpoint slice](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexportendpointslice-authorization.platform-mesh.io.yaml)

## 3. What do the resources mean?

### RoleAssignment

When Alice assigns Bob the `member` role, IAM writes a `RoleAssignment` in `payments`. The [example in the README](README.md#contract-used-for-the-poc) shows the whole spec.

| Field     | Meaning                                                                                    |
| --------- | ------------------------------------------------------------------------------------------ |
| `subject` | A kcp username, usually an email address in the fixture. The PoC accepts individual users. |
| `roleRef` | The built-in `owner` or `member` role.                                                     |
| `status`  | The projector's observed generation and `Reconciled` condition.                            |

The assignment lives with the workspace, so a recreated account starts with a new set of assignments. Deleting Bob's assignment requests revocation. When the backend update completes, the projector releases the finalizer and kcp can finish the deletion. Assignments awaiting `AccountInfo` report `AccountInfoPending` before projection.

### APIExportPolicy

A provider can make a workspace eligible to bind its API. After the binding exists, the workspace's role rules decide which users may act on its resources. Removing eligibility affects future bindings. Existing bindings and resource access have their own lifecycles.

In RBAC mode the experiment accepts the two forms OpenFGA accepts: an exact account path under `root:orgs`, or such a path with a trailing `:*` for the account and everything below it. `:root:orgs:*` makes every organization and account eligible, as in the platform's default policy. Other wildcards are rejected as `UnsupportedCapability`. Native RBAC has no hierarchy, so the projector expands each expression to the accounts that match their `AccountInfo` path and binds the kcp-issued `system:cluster:<id>` group of each one to exporter-side `bind` on the named export. The bindings are spread over 16 fixed buckets per policy and found again by label, so removing a policy or an account removes its grant. A new account becomes eligible on the next reconciliation, not instantly. The consumer workspace still controls local APIBinding creation. The portability suite creates its fixture binding as administrator. Ordinary-user binding and maximal permission policy parity remain open. [Policy implementation](internal/authz/policy.go) · [kcp cross-workspace binding test](https://github.com/kcp-dev/kcp/blob/v0.33.5/test/e2e/apibinding/cross_workspace_auth_test.go#L113-L139)

## 4. Follow the account through the system

1. **Alice creates `payments`.** Platform Mesh provisions its workspace and `AccountInfo`.
2. **The account operator assigns the creator.** With `--authorization-intent-enabled`, it creates an owner assignment named `creator` in `payments`.
3. **The projector applies it.** It installs a finalizer before writing backend permissions. Once the assignment is reconciled, the account operator records bootstrap completion on the parent Account and can finish making the Account ready.
4. **Alice adds Bob.** IAM creates Bob's member assignment in `payments`. With Dex and `--idm-provider=none`, IAM derives the known-user list from assignment subjects in the organization and its ready child accounts. The IAM role list shows explicit assignments.
5. **Another owner removes Alice's creator assignment.** The projector withdraws the direct access. The bootstrap marker survives the deletion, and Account validation prevents it from being reset. Both product OpenFGA creator-tuple writers are disabled when Tilt runs the PoC, so neither restores Alice's direct access.
6. **Access through another assignment still applies.** If Alice also owns `acme`, she keeps inherited access to `payments`. During account deletion, the account operator waits for assignment cleanup before the workspace disappears.

## 5. What does each backend do?

|                   | Native RBAC                                                                                                                                                                    | OpenFGA                                                                                                |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------ |
| Stored projection | Shared `ClusterRole` per assigned role and a `ClusterRoleBinding` per assignment UID. A child assignment can also add a name-scoped rule for the Account object in the parent. | A user-to-role tuple and a role-to-account link in the organization store identified by `AccountInfo`. |
| Provider rules    | Derived from APIBindings, bound schemas and provider permissions.                                                                                                              | The product operator generates the model from the bound exports and provider permissions.              |
| Overlap           | Each assignment has its own binding.                                                                                                                                           | Active assignments with finalizers can share a role link and, for the same user, a user-to-role tuple. |
| Owner inheritance | One inherited-owner binding per descendant workspace. The projector walks ancestor assignments to determine its subjects.                                                      | The product model follows parent tuples written by the operator.                                       |

For example, once `payments` binds a Widgets API, the default rules let Alice create widgets and let Bob update existing ones. A provider can set `create: member` so Bob can create widgets too. RBAC can apply direct role expressions and provider-defined verbs. It withholds verbs it cannot translate and reports `PermissionNotExpressible`. Self-bound exports use model defaults.

### Running without kcp admin

The projector holds no kcp admin credentials. It reaches workspaces only through APIExport virtual workspaces, with two identities that platform-mesh-operator issues as scoped provider connections ([Tilt](../../tilt/components/platformmesh/Tiltfile)):

| Identity                           | Exports, access                                                         | Used for                                                                   |
| ---------------------------------- | ----------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| `authz-controller-kubeconfig`      | `authorization.platform-mesh.io`, `system.platform-mesh.io`; read-write | RoleAssignments, all projected RBAC, APIExportPolicy finalizer and status. |
| `authz-controller-read-kubeconfig` | `core.platform-mesh.io`, `providers.platform-mesh.io`; read-only        | AccountInfo, APIBindings, APIResourceSchemas, ProviderPermissions.         |

The authorization export claims `clusterroles` and `clusterrolebindings` with the selector `authorization.platform-mesh.io/managed: "true"`. Every projected object carries that label. Through the virtual workspace the projector sees and changes only labelled RBAC objects; kcp adds the label to what it creates. The `workspace-admin` binding and other RBAC of a workspace stay out of its reach. Account and org workspaces bind the export by default, and so do provider workspaces now, for the APIExportPolicy projection. Children are found from the AccountInfo cache instead of Account and Workspace reads, which the projector has no access to. [Clients](cmd/authz.go) · [Claims](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexport-authorization.platform-mesh.io.yaml)

Known limits:

- Writes through a virtual workspace carry a `system:kcp:admin` warrant, so RBAC escalation checks do not limit the projector. It can bind any role, `cluster-admin` included, in a labelled binding in every workspace that binds the export. The limit is what the export claims and who has `apiexports/content` on it.
- Claims belong to the export, not to one consumer. Every identity with content access to the authorization export, iam-service today, has the same RBAC write access.
- kcp accepts default-binding claims only when the binding is created. Workspaces that existed before the claims need their bindings patched, or `defaultAPIBindingLifecycle: Maintain` on the WorkspaceType.
- The read-write identity has full content access to the `system` export, more than the APIExportPolicy finalizer and status writes need.
- Scoped tokens are valid for 7 days and the operator renews them in the Secret. The projector reads them at start and needs a restart after renewal, as iam-service does.
- The connections live in Tilt for the spike. Once the controller leaves `contrib/` they belong in `DefaultProviderConnections` (platform-mesh-operator).

## 6. Where is the code?

| Code                                                                                                                            | What to look for                                                |
| ------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------- |
| [RoleAssignment API](../../../apis/authorization/v1alpha1/roleassignment_types.go)                                              | Workspace scope, immutable subject and role, projection status. |
| [Creator initialization](../../../operators/account-operator/pkg/subroutines/authorizationintent/authorization_intent.go)       | Initial owner assignment, readiness and finalization.           |
| [Projector controller](internal/authz/controller.go) and [reconciler](internal/authz/reconcile.go)                              | Assignment watches, permission refresh and the backend switch.  |
| [RBAC catalog](internal/authz/catalog.go), [inheritance](internal/authz/inherit.go) and [OpenFGA tuples](internal/authz/fga.go) | Two ways to apply the same assignment.                          |
| [IAM backend](../../../services/iam-service/pkg/roleassignments/roleassignments.go)                                             | GraphQL role operations backed by workspace assignments.        |
| [Tilt component](../../tilt/components/authz-poc/Tiltfile) and [validation runner](validate.sh)                                 | Backend selection and evidence collection.                      |

## 7. What do we test and compare?

The [shared suite](cases.json) runs the same 35 expectations on both backends. It checks which operations a member or owner can perform, sibling isolation, overlap, inheritance and revocation. It also binds a second provider API, applies a permission override, and exercises IAM over its deployed GraphQL route.

The runner sends an actual API request and an access review for the same user, workspace, resource and verb. Probe writes use server-side dry run. The runner creates and deletes assignments during the test. It normally uses a self-access review. If the user cannot submit it, the administrator submits an exact-subject review in that workspace and the report records the fallback.

Results go under `results/openfga` or `results/rbac`. They include JSON, Markdown, JUnit, deployed component details and both shards' authorization configuration. The OpenFGA run also records product webhook calls and reads two tuple keys from the organization store. The runner allows up to six minutes for API and review outcomes to converge.

For a baseline on a fresh cluster, start the product OpenFGA stack and run the [two baseline cases](cases-baseline.json).

```sh
KIND_CLUSTER_NAME=platform-mesh-authz task tilt:up -- authz e2e --context=kind-platform-mesh-authz
task authz-poc:fixtures -- baseline
task authz-poc:validate -- baseline
```

After provisioning fixtures on a PoC cluster, the [experiment runner](experiments.sh) can also exercise outages, projector restarts, disposable-account recreation and wildcard binding eligibility. Run `task authz-poc:experiment EXPERIMENT=outage` on OpenFGA, use `EXPERIMENT=restart` or `EXPERIMENT=recreate` on either backend, or `EXPERIMENT=eligibility` on RBAC.
