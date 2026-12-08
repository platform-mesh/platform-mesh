# Platform Mesh authorization controller

The authorization controller reconciles account role bindings for OpenFGA or native kcp RBAC. The account operator and IAM publish the same bindings in both modes. The separate `authz-validate` binary exercises both backends against a Tilt deployment.

The [walkthrough](WALKTHROUGH.md) follows an account from creation through revocation and points to the code behind each step.

## What is implemented

- The account operator creates the creator's owner binding. IAM lists, creates and removes account role bindings through the authorization APIExport.
- kcp enforces the bindings directly with the `kube` backend. The controller reconciles the rules of the `platform-mesh:owner` and `platform-mesh:member` ClusterRoles, inherited owner bindings, and permissions on the Account object in its parent workspace.
- In OpenFGA mode the controller synchronizes user assignees to the organization store.
- In kube mode the controller watches APIExportPolicies and AccountInfos to reconcile which workspaces may bind each export.

## Authorization backend

Set the backend on the PlatformMesh instance. Omit it to use `openfga`.

```yaml
spec:
  authorization:
    backend: kube
```

With `kube`, platform-mesh-operator disables OpenFGA, pm-openfga-operator, the authorization webhook and its kcp configuration. It skips OpenFGA-specific kcp assets. IAM and the account operator publish bindings in both modes.

Tilt renders the PlatformMesh spec and the authz-controller Helm value `authorization.backend` from the same setting. It deploys the controller by default in both modes. Platform-mesh-operator provisions the controller's scoped kubeconfigs. Deploying the controller through the operator, injecting its Helm value, adding profiles, publishing the image and moving the controller out of `contrib/` are follow-up work. [Controller chart](../../../charts/authz-controller)

## Account role bindings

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

The account operator labels the creator binding with `authorization.platform-mesh.io/creator` and marks the parent Account with `authorization.platform-mesh.io/creator-published`. IAM identifies bindings it creates with `authorization.platform-mesh.io/managed-by: iam-service`.

For a child Account object in its parent workspace, members can get, update and patch it. Owners can also delete it. Provider permissions can override the ordinary resource defaults. [RBAC catalog](internal/authz/catalog.go) · [Parent Account rules](internal/authz/rbac.go)

## Known limits

- Use fresh clusters. Older workspaces can retain the bound RoleAssignment CRD, the earlier authorization labels, or finalizers from earlier builds.
- Upgrading existing installations requires a tuple-to-binding migration. IAM cannot list or revoke earlier tuple-only assignments, and the controller removes `user:` assignees with no backing binding. Emptying the old managed creator tuples can also briefly interrupt creator access. The roles upgrade scenario fails without a migration. [Upgrade scenario](../../../tests/upgrade/scenarios/roles.go)
- Namespace-level roles are no longer available. IAM's owner and member roles apply to `core.platform-mesh.io/Account`.
- Default Tilt and e2e environments need the controller for creator and member access. The Keycloak invite path with bindings has unit coverage. The shared live suite uses Dex.
- Account Ready records that the creator binding could be created. The creator may still be waiting for access.
- With the `kube` backend, an unlabelled binding can grant access while remaining invisible to the controller and IAM. Refusing Group subjects such as `system:authenticated` requires a ValidatingAdmissionPolicy. Owners can delete any ClusterRoleBinding in the workspace.
- OpenFGA skips Group subjects. Its existing model lets an owner bind any ClusterRole. The two account ClusterRoles are absent in this mode.

## Run

Start one fresh Tilt kind cluster at a time. Both modes use the same gateway port.

| Backend | Startup command                          |
| ------- | ---------------------------------------- |
| `openfga` | `task authz-poc:up`                      |
| `kube` | `task authz-poc:up -- --without=openfga` |

After Tilt is ready, run these commands from the monorepo root in a second terminal.

```sh
task authz-poc:fixtures
task authz-poc:validate
task authz-poc:report
```

If nested fixture creation runs before the parent creator gets access, rerun `task authz-poc:fixtures` after that access converges.

The default kind cluster is `platform-mesh-authz`. Use the same `KIND_CLUSTER_NAME` for startup, fixtures and validation if you override it. The runner checks that the exported administrator kubeconfig belongs to the selected cluster. The creator revocation case consumes the creator binding of `org-b`, so start fresh for each complete run. The [walkthrough](WALKTHROUGH.md#7-what-do-we-test-and-compare) covers reports and optional failure experiments.

Reports include the API request and access-review outcomes. The OpenFGA run also records webhook calls and reads sample tuples from the organization store. Live run output goes to the ignored `results/` directory.

## Local verification

```sh
task authz-poc:test
```
