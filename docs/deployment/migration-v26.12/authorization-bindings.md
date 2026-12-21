# Upgrade to binding-based authorization

Account and namespace grants are stored as managed Kubernetes bindings. The
authorization controller keeps OpenFGA in sync with those bindings when
`spec.authorization.backend` is `openfga`. The `kube` backend uses kcp RBAC.
Upgrade each installation on its existing backend.

Before upgrading an installation that uses `feature-disable-openfga`, remove
the toggle and set `spec.authorization.backend` to `kube` in the same change.
An existing OpenFGA installation can use the default. Keep
`spec.services.authorization-controller.enabled` set to `true`.

## What happens during an upgrade

1. **Preparing.** The operator records the installed backend and verifies the
   kcp workspaces and scoped authorization kubeconfigs. For an existing
   installation it checks that each account has finished initializing and
   fills missing AccountInfo store IDs from the organization Stores. Before
   pausing the old writers, the operator installs an Account admission policy
   that pauses creates, deletes, and spec changes. Status and metadata updates
   continue while admitted lifecycle operations finish.
2. **Quiescing.** The operator pauses the IAM, account and OpenFGA operator
   workloads that can change grants or accounts. It waits for the old writer
   pods to exit, including terminating pods. The Account admission webhook
   still validates updates during the handoff. OpenFGA and its authorization
   webhook continue to enforce existing access.
3. **Importing.** In an existing OpenFGA installation, the operator records
   the stable account and store inventory and deploys an import Job. The Job
   copies effective user role assignments to bindings, verifies each binding, and
   preserves the source tuples. The Job uses the two scoped authorization
   kubeconfigs. A fresh installation and an existing kube installation
   skip the import.
4. **Activating.** The operator marks existing accounts' creator publication
   complete and relinquishes ownership of the old creator tuples in the
   Store resources. Revoked creators stay revoked. The controller reports ready
   after its APIExport watches initialize. The operator removes the temporary
   Account admission policy, then resumes IAM and lifecycle writers with bindings
   as the source of role assignments.
5. **Active.** The authorization controller continuously reconciles role
   bindings. IAM lists and changes the bindings for account and namespace
   role assignments.

Account creation and changes to IAM grants pause during the handoff. Keep
out-of-band edits to Account resources, bindings, Store resources and OpenFGA
tuples on hold until the phase is `Active`.

## Observe and recover

Read `status.authorization.phase` and the `AuthorizationBindingsMigrated`
condition on the PlatformMesh resource. If the import is blocked, inspect
the condition, operator logs and the Job log in the PlatformMesh namespace.

```sh
kubectl -n platform-mesh-system get platformmesh -o yaml
kubectl -n platform-mesh-system logs job/authorization-controller-migration
```

The operator resumes from the persisted phase after a restart. The importer
can run again against the same inventory and will verify existing bindings
before continuing. For a terminal Job failure, correct the cause and
reconcile its release with Job replacement. Leave the inventory and rollout
status intact, and keep the writers paused until verification succeeds.

The import handles direct owner and member role assignments for accounts and
namespaces using the standard OpenFGA role keys. It stops if an effective
assignment uses a conditional tuple, wildcard, or other assignee that a user
binding cannot represent. Resolve the assignment in the source store before
retrying. Group subjects in kube bindings are supported by kcp and are
specific to that backend.

OpenFGA checks and assignments use the exact authenticated kcp username.
The standard email login needs no conversion. OpenFGA role assignments reject
usernames with colons, userset separators, or wildcard syntax. Native kube
bindings can still use colon-containing usernames. The import preserves the
identity recorded in each existing tuple. If an earlier creator tuple used
dots in place of colons, verify who was intended to receive the role before
removing that assignment and assigning the role to a supported login.

IAM lists labelled managed bindings. In kube installations, kcp also
enforces other native bindings in the workspace. OpenFGA access follows
binding reconciliation, so an Account's Ready condition can arrive before
the creator's grant takes effect. After a revocation, kcp can reuse an earlier
allow decision until its configured authorization webhook cache entry expires.
