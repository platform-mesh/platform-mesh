# Upgrade to binding-based authorization

Account and namespace grants are stored as managed Kubernetes bindings. The
authorization controller keeps OpenFGA in sync with those bindings when
`spec.authorization.backend` is `openfga`. The `kube` backend uses kcp RBAC.
Upgrade each installation on its existing backend.

Fresh installations need no migration. For upgrades from releases older
than v26.11, first complete the v26.11 upgrade using its matching pmctl.
The earlier database migration stops OpenFGA, which this import needs.

## Schedule a maintenance window

Back up kcp and OpenFGA together. Suspend external changes to accounts, role
assignments and writer replica counts, including automation and autoscalers.
Wait for account creation and deletion to finish. Keep the freeze in place
through both phases. Use the new pmctl with administrative access to the
installation and connectivity to kcp. Substitute your installed version and
pass the same kubeconfig to both commands.

1. Run `pmctl migrate --from v26.11.1 --phase before` on the old installation.
   The command checks the account inventory, records creator publication,
   pauses IAM, account and OpenFGA operator deployments, then checks the
   inventory again. For OpenFGA it reads each organization store through a
   Kubernetes pod port-forward and creates managed bindings through kcp.
   Kube installations skip the tuple import. A successful run records
   `authorization.platform-mesh.io/migrated-backend` on the PlatformMesh.
2. Upgrade the installation with `spec.services.authorization-controller.enabled`
   set to `true`. Replace `feature-disable-openfga` with
   `spec.authorization.backend: kube` in the same update. Existing OpenFGA
   installations can use the default. Switching backends is unsupported.
3. Once the operator records the backend in `status.authorization.backend`
   and the authorization controller is available, run
   `pmctl migrate --from v26.11.1 --phase after`. This restores paused
   deployments still at zero from their
   `authorization.platform-mesh.io/previous-replicas` annotations, waits for
   availability and clears those annotations. Check access with representative
   owner and member logins before reopening writes.

## Recovery

Both phases can be retried. If the inventory changed before import, restore
the old writer replica counts from their annotations, finish pending lifecycle
operations and repeat the first phase. If import started, keep writers paused,
resolve any conflicting bindings or unsupported assignments and retry. Existing
matching bindings are safe to import again. Do not bypass the migration check by
adding the marker manually. To roll back a partial migration, restore the old
release and both backups together before accepting writes.

## Supported identities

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
