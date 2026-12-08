# Authorization modularization PoC

Platform Mesh already runs Keycloak and OpenFGA in separate operators. This PoC asks a narrower question. Can the account operator and IAM describe who should have access to an account workspace through one API and get the same behavior from the product OpenFGA stack and native kcp RBAC?

The [walkthrough](WALKTHROUGH.md) follows an account from creation through revocation and points to the code behind each step.

## What is implemented

- The account operator creates the creator's owner binding. IAM lists, creates and removes account role bindings with `--access-backend=roleassignments`.
- kcp enforces the bindings directly in RBAC mode. The controller maintains the role rules, inherited owners and rules for the Account object in the parent workspace.
- In OpenFGA mode the controller synchronizes user assignees to the organization store. Both modes use the same validation suite.

## Contract used for the PoC

Apply this binding in `root:orgs:org-a` to make Alice a member of that organization.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: alice-member
  labels:
    authorization.platform-mesh.io/managed: "true"
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: platform-mesh:member
subjects:
- apiGroup: rbac.authorization.k8s.io
  kind: User
  name: alice@example.com
```

An assignment has the managed label shown above, references `platform-mesh:owner` or `platform-mesh:member`, and has no `authorization.platform-mesh.io/inherited` label. The workspace supplies the scope. Edit the subjects or delete the binding to revoke a grant. A subject keeps access supplied by any other binding.

| Role | Account permissions |
| --- | --- |
| `member` | Use the workspace, create subaccounts and read ClusterRoleBindings. Default provider-resource verbs are get, list, watch, update, patch and delete. |
| `owner` | Member permissions plus provider-resource create, binding create/update/patch/delete, and owner access in descendants. Native RBAC grants bind on the two account roles. |

For a child Account object in its parent workspace, members can get, update and patch it. Owners can also delete it. Provider permissions can override the ordinary resource defaults. [RBAC catalog](internal/authz/catalog.go) · [Parent Account rules](internal/authz/rbac.go)

## Known limits

- Use fresh clusters. Existing workspaces can retain the old bound RoleAssignment CRD, and Accounts from earlier PoC builds can retain their old finalizer.
- OpenFGA reconciliation deletes `user:` assignees on account roles when no binding backs them. Create the corresponding bindings before switching existing data to this controller.
- Account Ready records that the creator binding could be created. The creator may still be waiting for access.
- In RBAC mode, an unlabelled binding can grant access while remaining invisible to the controller and IAM. Refusing Group subjects such as `system:authenticated` requires a ValidatingAdmissionPolicy. Owners can delete any ClusterRoleBinding in the workspace.
- OpenFGA skips Group subjects. Its existing model lets an owner bind any ClusterRole. The two account ClusterRoles are absent in this mode.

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

If nested fixture creation runs before the parent creator gets access, rerun `task authz-poc:fixtures` after that access converges.

The default kind cluster is `platform-mesh-authz`. Use the same `KIND_CLUSTER_NAME` for startup, fixtures and validation if you override it. The runner checks that the exported administrator kubeconfig belongs to the selected cluster. The creator revocation case consumes the bootstrap assignment of `org-b`, so start fresh for each complete run. The [walkthrough](WALKTHROUGH.md#7-what-do-we-test-and-compare) covers reports, the baseline and optional failure experiments.

Reports include the API request and access-review outcomes. The OpenFGA run also records webhook calls and reads sample tuples from the organization store. Live run output goes to the ignored `results/` directory.

## Local verification

```sh
task authz-poc:test
```
