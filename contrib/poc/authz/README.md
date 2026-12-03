# Authorization modularization PoC

Platform Mesh already runs Keycloak and OpenFGA in separate operators. This PoC asks a narrower question. Can the account operator and IAM describe who should have access to an account workspace through one API and get the same behavior from the product OpenFGA stack and native kcp RBAC?

The [walkthrough](WALKTHROUGH.md) follows an account from creation through revocation and points to the code behind each step.

## What is implemented

- A workspace-scoped `RoleAssignment` for one user and one role. The account operator creates the creator's owner assignment. IAM creates and removes assignments through `--access-backend=roleassignments`.
- A standalone projector that watches assignments through the authorization API export and updates their status. The OpenFGA implementation writes to the product organization stores. The RBAC implementation derives provider rules from bound APIs and materializes inherited ownership in descendant workspaces.
- One validation suite that compares API requests and access reviews on both backends. Tilt uses its existing OpenFGA toggle to select the backend.

## Contract used for the PoC

Create a `RoleAssignment` in the workspace whose contents it governs. For example, create this object in `root:orgs:org-a` to make Alice a member of that organization:

```yaml
apiVersion: authorization.platform-mesh.io/v1alpha1
kind: RoleAssignment
metadata:
  name: alice-member
spec:
  subject:
    kind: User
    name: alice@example.com
  roleRef: member
```

The subject and role are immutable. The workspace supplies the scope. `Reconciled=True` for the current generation means the projector applied the assignment. To revoke it, delete the object. Its finalizer holds deletion open until the projector cleans up the backend permissions. Other assignments can still provide the same access.

| Role     | Account permissions                                                                                                                                       |
| -------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `member` | Use the workspace, create subaccounts and read role assignments. For bound provider resources, the default is get, list, watch, update, patch and delete. |
| `owner`  | All member permissions by default, plus provider-resource create, assignment create/delete, and owner access in descendants.                              |

For the named child Account object in its parent workspace, members can get, update and patch it. Owners can also delete it. Provider permissions can override the ordinary resource defaults. Assignment metadata updates require administrative access, which protects the cleanup finalizer. [RBAC catalog](internal/authz/catalog.go) · [Parent Account rules](internal/authz/rbac.go)

## Run

Start one fresh Tilt kind cluster at a time. Both modes use the same gateway port.

| Backend | Startup command                          |
| ------- | ---------------------------------------- |
| OpenFGA | `task authz-poc:up`                      |
| RBAC    | `task authz-poc:up -- --without=openfga` |

After Tilt is ready, run these commands from the monorepo root in a second terminal.

```sh
task authz-poc:fixtures
task authz-poc:validate
task authz-poc:report
```

The default kind cluster is `platform-mesh-authz`. Use the same `KIND_CLUSTER_NAME` for startup, fixtures and validation if you override it. The runner checks that the exported administrator kubeconfig belongs to the selected cluster. The creator revocation case consumes the bootstrap assignment of `org-b`, so start fresh for each complete run. The [walkthrough](WALKTHROUGH.md#7-what-do-we-test-and-compare) covers reports, the baseline and optional failure experiments.

## Recorded comparison

| Observation                                              | OpenFGA                                                                                                | Native RBAC                                                                                 |
| -------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------- |
| Shared scenarios                                         | 35/35 passed                                                                                           | 35/35 passed                                                                                |
| IAM assign, known users and remove                       | Passed                                                                                                 | Passed                                                                                      |
| Creator revocation followed by another Account reconcile | Passed                                                                                                 | Passed                                                                                      |
| Decision path                                            | Product webhook logged fixture checks, and both owner tuple keys were read from the organization store | Deployment inventory and both shard configurations showed native RBAC with OpenFGA disabled |

The removal timings include fixture actions and polling. The OpenFGA run kept the product webhook's cache settings. Run output goes to the ignored `results/` directory.

## Local verification and generation

```sh
task authz-poc:test
task authz-poc:generate
```