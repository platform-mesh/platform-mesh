# Account authorization walkthrough

Can the account operator and IAM describe the access they need without knowing which backend will enforce it? Follow Alice as she creates an account, shares it with Bob, and later has her initial access revoked.

## 1. The main change

Alice creates the `payments` account under `acme`. The Account object lives in `acme`. Her owner assignment lives **inside `payments`**, the workspace it governs. The account operator, IAM and account owners can all express access through the same resource. kcp enforces the binding with the `kube` backend. In OpenFGA mode the controller watches the binding and synchronizes the organization store.

```mermaid
flowchart LR
    Setting["PlatformMesh spec.authorization.backend"] --> Operator["PlatformMesh operator configures OpenFGA and kcp"]
    Setting --> Controller["authz-controller"]
    Producer["Account operator, IAM or account owner"] --> Assignment["Labelled ClusterRoleBinding in payments"]
    Assignment --> RBAC["kcp enforces the binding in kube mode"]
    Assignment --> Controller
    Controller --> Roles["Account ClusterRole rules, inheritance and parent Account permissions"]
    Controller --> OpenFGA["OpenFGA organization-store tuples"]
```

Tilt passes the PlatformMesh backend to the controller as the Helm value `authorization.backend`. Both values default to `openfga`. Both modes run the same access suite. [Backend configuration](README.md#authorization-backend)

## 2. Where are the boundaries?

| Interaction                             | What crosses the boundary                                                      |
| --------------------------------------- | ------------------------------------------------------------------------------ |
| Account operator or IAM → authorization | A labelled `ClusterRoleBinding` in the account workspace.                              |
| User → kcp                              | A normal API request. kcp evaluates RBAC or calls the product OpenFGA webhook. |
| IAM → kcp                               | A self-access review with the IAM operation, such as `manage_iam_roles`.       |
| Provider → API consumer                 | An `APIExportPolicy` that describes which workspaces may bind the API.         |

The authorization export is published from `root:platform-mesh-system`. Account and organization workspaces bind it by default. The claims-only export serves labelled ClusterRoles and ClusterRoleBindings through its virtual workspace. Each assignment is still stored in the workspace that owns it. [API export](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexport-authorization.platform-mesh.io.yaml) · [Endpoint slice](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexportendpointslice-authorization.platform-mesh.io.yaml)

## 3. What do the resources mean?

### Account role binding

When Alice assigns Bob the `member` role, IAM writes a binding in `payments` with `roleRef.name: platform-mesh:member` and Bob as a User subject. The [binding example](README.md#account-role-bindings) shows the required labels and fields. One binding can name multiple subjects. kcp treats the role reference as immutable.

The assignment lives with the workspace, so a recreated account starts with a new set of assignments. Deleting Bob's binding removes direct RBAC access immediately once the role exists. OpenFGA access follows when the controller sees that no binding lists him for that role.

### APIExportPolicy

A provider can make a workspace eligible to bind its API. After the binding exists, the workspace's authorization rules decide which users may act on its resources. Removing eligibility affects future bindings. Existing bindings and resource access have their own lifecycles.

With `kube`, the controller accepts the same account paths as the OpenFGA operator. An exact path under `root:orgs` matches one workspace. A trailing `:*` includes its descendants. Use `:root:orgs:*` to include every organization and account. The controller reports other wildcard forms as `UnsupportedCapability`.

The controller watches APIExportPolicies through the system export and AccountInfos through the core export. When an AccountInfo appears or disappears, it queues each policy to recompute the matching workspaces. In the provider workspace it grants `bind` on the named export to each matching `system:cluster:<id>` group. One ClusterRole is named `platform-mesh:apiexportpolicy:<uid>`. Up to 16 bindings use that name with a bucket suffix. The `authorization.platform-mesh.io/policy` label identifies objects during cleanup, and the `authorization.platform-mesh.io/export-ref` annotation records the previous export when the reference changes. The controller adds the `authorization.platform-mesh.io/apiexportpolicy` finalizer before writing RBAC resources.

The consumer workspace controls local APIBinding creation. The validation suite creates its shared fixture binding as administrator and runs a separate eligibility check as an ordinary user. [APIExportPolicy reconciler](internal/authz/apiexportpolicy_reconciler.go)

## 4. Follow the account through the system

1. **Alice creates `payments`.** Platform Mesh provisions its workspace and `AccountInfo`.
2. **The account operator assigns the creator.** It creates the `creator` owner binding inside `payments` with the `authorization.platform-mesh.io/creator` label. It adds the `authorization.platform-mesh.io/creator-published` annotation to the parent Account.
3. **The controller reconciles the workspace.** Binding and AccountInfo events share a single queue key per workspace. The controller reads the current bindings on each pass. Startup AccountInfo events also reconcile workspaces whose last binding was deleted while the controller was down.
4. **Alice adds Bob.** IAM creates a member binding in `payments` through the authorization export. IAM lists explicit User subjects for each role and counts each user once. With Dex and `--idm-provider=none`, known users come from bindings in the organization and its ready child accounts. With Keycloak, it looks up users in the directory and creates invites for unknown users.
5. **Another owner removes Alice's creator grant.** IAM deletes a binding when its last subject is removed, or updates its subjects when others remain. The creator publication annotation survives deletion and prevents a later Account reconcile from restoring the binding.
6. **Access through another binding still applies.** If Alice also owns `acme`, she keeps inherited access to `payments`. Account deletion removes the workspace and its bindings. The OpenFGA account terminator cleans up that account's tuples.

## 5. What does each backend do?

| | `kube` (native RBAC) | `openfga` |
| --- | --- | --- |
| Local access | kcp evaluates the binding against the two account ClusterRoles. | The kcp webhook checks the organization store. The account ClusterRoles are absent. |
| Provider rules | The controller derives the rules from APIBindings, bound schemas and ProviderPermissions. | The product operator generates the model from the bound exports and ProviderPermissions. |
| Overlap | kcp grants access while any binding supplies it. | The controller reads each role's assignee tuples in pages and writes the difference from all current User subjects. A role link remains while any assignee exists. |
| Owner inheritance | The controller enqueues descendants for owner binding changes and writes one inherited-owner binding per descendant. | The product model follows parent tuples written by the operator. |
| Parent Account object | The controller writes a role and binding per account role. An owner reference lets kcp remove them when the Account is deleted. | The account relations in the product model govern the Account object. |

For example, the default rules let Alice create widgets and let Bob update existing ones. A provider can set `create: member` so Bob can create widgets too. Native RBAC supports direct role expressions and provider-defined verbs. It withholds verbs it cannot translate and lists them in the ClusterRole annotation `authorization.platform-mesh.io/not-expressible`. Self-bound exports use model defaults.

### Running without kcp admin

The controller uses two identities that platform-mesh-operator issues as scoped default provider connections for APIExport virtual workspaces. [Provider connections](../../../operators/platform-mesh-operator/pkg/subroutines/defaults.go)

| Identity                           | Exports, access                                                         | Used for                                                                   |
| ---------------------------------- | ----------------------------------------------------------------------- | -------------------------------------------------------------------------- |
| `authz-controller-kubeconfig`      | `authorization.platform-mesh.io`, `system.platform-mesh.io`; read-write | Account role bindings, managed RBAC and APIExportPolicy reconciliation. |
| `authz-controller-read-kubeconfig` | `core.platform-mesh.io`, `providers.platform-mesh.io`; read-only        | Accounts, AccountInfos, APIBindings, APIResourceSchemas and ProviderPermissions.         |

The authorization export claims `clusterroles` and `clusterrolebindings` with the selector `authorization.platform-mesh.io/managed: "true"`. Every managed RBAC object carries that label. Through the virtual workspace the controller sees and changes only labelled RBAC objects. kcp adds the label to what it creates. The `workspace-admin` binding and other RBAC of a workspace stay out of its reach. Account and org workspaces bind the export by default, and so do provider workspaces that hold APIExportPolicy binding permissions. The controller finds descendants from the AccountInfo cache and reads the parent Account UID through the core export. [Clients](cmd/authz-controller/main.go) · [Claims](../../../apis/static-assets/kcp/01-platform-mesh-system/apiexport-authorization.platform-mesh.io.yaml)

See the [backend limits](README.md#known-limits) for deployment and subject semantics. The scoped connections have these constraints.

- Writes through a virtual workspace carry a `system:kcp:admin` warrant, so RBAC escalation checks do not limit the controller. It can bind any role, `cluster-admin` included, in a labelled binding in every workspace that binds the export. The limit is what the export claims and who has `apiexports/content` on it.
- Claims belong to the export, not to one consumer. Every identity with content access to the authorization export, iam-service today, has the same RBAC write access.
- kcp accepts default-binding claims only when the binding is created. Workspaces that existed before the claims need their bindings patched, or `defaultAPIBindingLifecycle: Maintain` on the WorkspaceType.
- The read-write identity has full content access to the `system` export, more than the APIExportPolicy finalizer and status writes need.
- Scoped tokens are valid for 7 days and the operator renews them in the Secret. The controller reads them at start and needs a restart after renewal, as iam-service does.

## 6. Where is the code?

| Code                                                                                                                            | What to look for                                                |
| ------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------- |
| [Binding contract](../../../apis/authorization/authorization.go)                                              | Labels, account role names and binding construction. |
| [Creator initialization](../../../operators/account-operator/pkg/subroutines/creatorbinding/creatorbinding.go)       | Initial owner binding and creator publication annotation.           |
| [Account reconciler](internal/authz/account_reconciler.go) | Binding watches, permission refresh, and backend selection. |
| [APIExportPolicy reconciler](internal/authz/apiexportpolicy_reconciler.go) | Watched policy and AccountInfo changes update binding eligibility in kube mode. |
| [Controller command](cmd/authz-controller/main.go) and [validation command](cmd/authz-validate/main.go) | Separate runtime and validation binaries. |
| [RBAC catalog](internal/authz/catalog.go), [inheritance](internal/authz/inherit.go) and [OpenFGA tuples](internal/authz/fga.go) | ClusterRole rules, inheritance, and tuple synchronization.                          |
| [IAM backend](../../../services/iam-service/pkg/roleassignments/roleassignments.go)                                             | GraphQL role operations backed by workspace assignments.        |
| [Tilt component](../../tilt/components/authz-controller/Tiltfile) and [validation runner](validate.sh)                                 | Backend selection and evidence collection.                      |

## 7. What do we test and compare?

The [shared suite](cases.json) runs the same 35 expectations on both backends. It checks which operations a member or owner can perform, sibling isolation, overlap, inheritance and revocation. It also binds a second provider API, applies a permission override, and exercises IAM over its deployed GraphQL route.

The runner sends an actual API request and an access review for the same user, workspace, resource and verb. Probe writes use server-side dry run. The runner creates and deletes bindings as administrator, then checks API requests and access reviews for convergence. It normally uses a self-access review. If the user cannot submit it, the administrator submits an exact-subject review in that workspace and the report records the fallback.

Results go under `results/openfga` or `results/kube`. They include JSON, Markdown, JUnit, deployed component details and both shards' authorization configuration. The OpenFGA run also records product webhook calls and reads two tuple keys from the organization store. The runner allows up to six minutes for API and review outcomes to converge.

After provisioning fixtures on a PoC cluster, the [experiment runner](experiments.sh) can also exercise outages, controller restarts, disposable-account recreation and wildcard binding eligibility. Run `task authz-poc:experiment EXPERIMENT=outage` on OpenFGA, use `EXPERIMENT=restart` or `EXPERIMENT=recreate` on either backend, or `EXPERIMENT=eligibility` with `kube`.

The restart experiment verifies that kube grants and revokes direct workspace access while the controller is stopped. In OpenFGA mode, both changes converge after the controller returns.
