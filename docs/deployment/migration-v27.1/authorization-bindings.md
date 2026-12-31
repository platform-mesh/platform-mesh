# Upgrade to binding-based authorization

Account and namespace roles are stored as managed Kubernetes role bindings.
With `spec.authorization.backend: openfga` the authorization controller keeps
OpenFGA in sync with those bindings, with `kube` kcp enforces them directly.

Earlier releases kept the roles in OpenFGA. The platform-mesh-operator copies
them to role bindings while it upgrades the installation. There is no command
to run and nothing to pause.

## Before upgrading

1. Back up kcp and OpenFGA together.
2. Set `spec.services.authorization-controller.enabled` to `true`.
3. If the installation uses the `feature-disable-openfga` toggle, replace it
   with `spec.authorization.backend: kube`. Installations with OpenFGA keep the
   default backend. An installation cannot switch from one backend to the other.
4. Installations older than v26.11 also need the
   [v26.11 database migration](../migration-v26.11/README.md).

Avoid changing roles while the upgrade rolls out. A role that the old IAM
service writes to OpenFGA after the account was copied has no role binding, and
the authorization controller removes it again.

## What the operator does

For every ready account workspace under `root:orgs` without an APIBinding for
`authorization.platform-mesh.io`, the operator

1. reads the owners and members of the account and its existing namespaces from
   OpenFGA and creates a role binding for each,
2. marks the creator of the Account as published, so that a creator whose role
   was revoked does not get it back,
3. creates the APIBinding.

The authorization controller and the IAM service reach a workspace through that
APIBinding, so they never see one that is only partly copied. A workspace that
has it is not copied again: from then on the role bindings count.

The operator also takes the creator of each organization out of its `Store`.

Installations with the `kube` backend have no roles in OpenFGA. The operator
only creates the APIBinding, and the account operator then makes the creator of
each account its owner.

### Creators whose owner role was revoked

Earlier releases made the creator of an account its owner again whenever they
reconciled the account, also after the role was revoked. The operator finds the
removal in the change log of OpenFGA, does not copy the role, and logs
`Skipped the owner role of the account's creator`.

OpenFGA does not record who assigned a role. A creator who was removed and then
made owner again on purpose is skipped as well. An owner of the parent account
or another owner can assign the role again. If the creator is the only owner of
an organization, the role is kept and logged.

## Verify

```sh
kubectl -n platform-mesh-system get platformmesh platform-mesh -o yaml
```

The `KcpsetupSubroutine` condition is true once all workspaces are copied. Check
the members of an existing account and namespace in the portal.

## When the copy fails

The operator stops at the workspace it could not copy, names it in the
condition and its log, and tries again. Workspaces that were not copied keep
their roles in OpenFGA. The usual causes are:

- OpenFGA is not available. The operator connects to the `openfga` service in
  the namespace of the PlatformMesh, on port 8081, so it has to run in the same
  cluster.
- The `Store` of an organization has no `status.storeId`.

## Assignments that are not copied

A role binding names one user. The operator skips assignments with a condition,
a wildcard, or an assignee that is not a plain user, and logs
`Skipped a role assignment that cannot be expressed as a role binding of a user`
with the workspace and the assignee. Assign those roles again to the users who
need them. Roles in namespaces that no longer exist are skipped as well.

The copy keeps each user name as it is in OpenFGA. Earlier releases wrote the
creator of an account with dots in place of colons. If a user name contained
colons, assign the role again to the name the user logs in with.
