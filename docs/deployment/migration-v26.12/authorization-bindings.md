# Upgrade to binding-based authorization

Account and namespace grants are stored as managed Kubernetes bindings. The
authorization controller keeps OpenFGA in sync with those bindings when
`spec.authorization.backend` is `openfga`. The `kube` backend uses kcp RBAC.
Upgrade each installation on its existing backend.

Fresh installations need no migration. For upgrades from releases older
than v26.11, first complete the v26.11 upgrade using its matching pmctl.
The earlier database migration stops OpenFGA, which this import needs.

The v26.12 migration applies to v26.11.x installations. Both dry-run and
execution reject older sources before any migration runs. For those sources
follow the [v26.11 database migration](../migration-v26.11/README.md) first.
Starting at v26.12.0 this migration is no longer pending.

## Prepare a maintenance window

1. Back up kcp and OpenFGA together. Wait for account creation and deletion to
   finish. Freeze changes to accounts, namespaces and role assignments through
   the final access checks. Disable writer autoscalers and remove replica or
   post-renderer overrides that conflict with the pause.
2. Keep the Platform Mesh operator and Flux running. For GitOps deployments,
   suspend external reconciliation of the profile and PlatformMesh. Preserve
   the migration annotation through the upgrade. If the external source cannot
   be suspended, arrange an exclusive maintenance window before proceeding.
3. Use the new pmctl with Kubernetes admin access, pod port-forward permission
   and connectivity to kcp. Select an empty private directory per installation.
   Preserve it between commands and through the rollback window. It contains
   the original profile, which can include passwords, and the verification
   record. Keep the database backups separately.

## Before upgrading

Use the installed version and the same kubeconfig and directory for both phases.

```sh
export KUBECONFIG=/path/to/installation.kubeconfig
backup="$HOME/pm-backups/mesh-26.11.1"
pmctl migrate --from v26.11.1 --dry-run
pmctl migrate --from v26.11.1 --phase before --backup-dir "$backup"
```

Expect a check mark for each completed step, including these steps on OpenFGA.

```text
✓ Backing up the installation profile
✓ Checking account inventory
✓ Stopping authorization writers
✓ Importing OpenFGA role assignments
✓ Comparing bindings with the frozen inventory
✓ Transferring creator tuple ownership
```

pmctl saves `authorization-profile.yaml` before editing the v26.11
`platform-mesh-profile` ConfigMap. It marks existing creators as already
published to prevent revoked access from returning. The profile sets account
operator replicas to zero and adds Flux post-renderers to the IAM and OpenFGA
operator releases. Wait for pmctl to confirm the writer pods have exited.
The OpenFGA server and authorization webhook stay available.

pmctl checks the inventory again, reads each organization store via a pod
port-forward, and compares effective assignments with managed bindings.
Kube installations skip the tuple import and record existing assignments.
The private `authorization-state.json` records installation and workspace
identities, counts and checksums. Copy the completed directory to safe storage.
Only upgrade after the command succeeds.

## Upgrade and verify

Enable `spec.services.authorization-controller.enabled`. Replace
`feature-disable-openfga` with `spec.authorization.backend: kube` in the
same update. Existing OpenFGA installations can use the default. Switching
backends is unsupported. Supply the intended post-upgrade replica counts in
the new service configuration. Do not copy temporary zero-replica settings
into service Secrets or overrides.

The new operator keeps writers paused while the PlatformMesh carries
`authorization.platform-mesh.io/migrated-backend`. Once it has recorded
`status.authorization.backend` and the authorization controller is available,
run the following command.

```sh
pmctl migrate --from v26.11.1 --phase after --backup-dir "$backup"
kubectl -n platform-mesh-system get helmreleases,deployments
```

Expect successful verification of workspace identities and role assignments,
followed by writer resumption. pmctl removes the temporary annotation and
waits for the configured replicas to become available. Verify IAM membership
for an existing account and namespace. Sign in as a member and read a known
object in the granted namespace. Confirm a revoked creator remains denied.
Re-enable automation and reopen writes only after these checks pass.

## Recovery

- **Interrupted before import.** Retry with the same directory. If account
  lifecycle work must finish first, restore the original profile from
  `authorization-profile.yaml` in the owning source. For a directly managed
  profile, replace only `data["profile.yaml"]` on the ConfigMap. Request
  reconciliation using the command below and wait for writer availability.
  Finish pending operations, freeze changes and repeat the first phase.
- **Partial import.** Keep writers paused. Resolve reported collisions or
  unsupported assignments and repeat the first phase. Matching assignments
  are safe to import again. Do not resume the old writers against a partial
  import.
- **Verification failure.** Restore the exact prepared directory if missing
  or damaged. Check the reported workspace, account UID, store and bindings
  against the original backups. Repair the discrepancy and rerun the same
  phase. Never edit checksums or remove the marker to bypass verification.
- **Interrupted after release.** Repeat the after command to wait for rollout.
  Correct failed service configuration in its owning source.
- **Rollback.** Restore the old release, original profile and coordinated kcp
  and OpenFGA backups before permitting writes. For external GitOps, restore
  the corresponding source revision and remove temporary pause settings there.

```sh
kubectl -n platform-mesh-system annotate platformmesh platform-mesh \
  reconcile.fluxcd.io/requestedAt="$(date -u +%Y-%m-%dT%H:%M:%SZ)" --overwrite
```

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
