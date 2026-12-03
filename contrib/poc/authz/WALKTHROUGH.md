# Authorization modularization PoC walkthrough

The PoC asks: **can account lifecycle code and iam-service describe the access
they need without knowing whether OpenFGA or native RBAC will enforce it?**

It introduces a small authorization intent API, runs its reconciliation in a
separate process, and checks access through real kcp requests. Each profile uses
a fresh deployment; moving existing permissions between backends is outside its
scope.

## 1. The main change

Upstream runs the OpenFGA lifecycle and Keycloak lifecycle in separate operators.
With the PoC enabled, access to an account is written as an `AuthorizationGrant`
**inside the account workspace it governs**, like a RoleBinding. The grant names
a user and a role. A separate `authz-controller` translates it into the selected
backend.

```mermaid
flowchart LR
    Producer["Account operator, iam-service or account owner"] --> Intent["AuthorizationGrant in the account workspace"]
    Intent --> Controller["authz-controller"]
    Controller --> RBAC["Native roles and bindings"]
    Controller --> FGA["OpenFGA relationships"]
    Controller --> Status["Grant status"]
    Status --> Producer
```

Each deployment selects one backend. The diagram shows the two implementations
available for comparison.

The account operator writes the creator's grant. With `--access-backend=roleassignments`,
iam-service writes role assignments as grants instead of OpenFGA tuples. Account
owners can also manage grants directly with kubectl. The authorization controller
owns its backend projection and status. Intent profiles omit the legacy
authorization writers so two implementations do not compete to manage the same
permissions.

Here, **projection** means translating a stored grant into the permissions the
backend understands. **Reconciliation** means repeatedly checking that those
permissions match the grant, including after retries or revocation.

### Why a grant API at all?

`Account.spec.creator` alone covers only creator access. In OpenFGA mode every
other assignment goes through iam-service writing tuples, so RBAC mode would have
no way to manage members. The grant is the single write path for account access:
the backends' bindings and tuples become derived state, not a second API to keep
in sync.

## 2. What is a boundary here?

| Boundary                                     | Agreement in this PoC                                                                                                                  |
| -------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| Account lifecycle and IAM → authorization    | Write `AuthorizationGrant`; observe its reconciliation status. Neither chooses FGA tuples or RBAC bindings.                            |
| API access → authorization decision          | Send an ordinary request to kcp. In the FGA profile, kcp calls the authorization webhook using `SubjectAccessReview`.                  |
| iam-service caller check → authorization     | iam-service sends a `SelfSubjectAccessReview` with its IAM verbs (`manage_iam_roles`, …). Both backends answer it from the same roles. |
| Provider → API consumer                      | `APIExportPolicy` describes which workspaces may bind a provider's API.                                                                |

For example, “member may read this account's contents” is intent. The name of an
FGA relation or a generated ClusterRoleBinding is an implementation detail owned
by the authorization module.

## 3. Which KRM contracts exist?

The PoC adds **one new resource kind**, `AuthorizationGrant`. It also gives an
existing resource, `APIExportPolicy`, a limited backend-independent implementation.

### AuthorizationGrant: who should have access?

Example: an owner of `org-a` creates this object in `root:orgs:org-a`, the
workspace whose contents it governs.

```yaml
apiVersion: core.platform-mesh.io/v1alpha1
kind: AuthorizationGrant
metadata:
  name: example-member
spec:
  subject:
    kind: User
    name: member@example.com
  roleRef: member
```

| Field     | Meaning and reason                                                                                                            |
| --------- | ----------------------------------------------------------------------------------------------------------------------------- |
| `subject` | The kcp username. The PoC supports `User`; with the default Keycloak setup the username is the email address.                 |
| `roleRef` | Either `owner` or `member`, the iam-service roles for Accounts. Fixed names defined in code, not references to Role resources. |

Both fields are immutable. The grant has no account reference: its scope is the
workspace it lives in, so a recreated account, which gets a new workspace, can
never inherit an old grant. It has no active/revoked state: **deleting the grant
revokes it.**

Grants govern account workspaces only. A grant in a workspace without an
`AccountInfo`, such as `root:orgs`, is never projected and reports
`Reconciled=False` with reason `AccountInfoPending`.

The role catalog is deliberately small:

| Role     | Permissions                                                                                                                                      |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `member` | Read AccountInfo, child Account objects, grants and HTTPBins. IAM verbs `get_iam_roles` and `get_iam_users`.                                     |
| `owner`  | Member permissions, plus create/update/patch/delete HTTPBins, child Accounts and grants. IAM verb `manage_iam_roles`.                           |

The native rules also include workspace entry and self access reviews. Neither
role grants RBAC management or secret access. Owners can only grant `owner` or
`member`, so managing grants cannot escalate beyond the catalog. HTTPBin is the
example provider API used to test a meaningful read/write distinction.

The controller writes status, for example:

```yaml
status:
  observedGeneration: 1
  conditions:
    - type: Reconciled
      status: "True"
      reason: Reconciled
      message: backend matches desired state
      observedGeneration: 1
      lastTransitionTime: "2026-11-26T14:04:04Z"
```

A matching generation and `Reconciled=True` mean the controller applied the
grant. On deletion the controller removes the backend permissions before it
releases its finalizer.

On the RBAC backend an `owner` grant reconciles with the message "owner is not
inherited by descendant workspaces on the rbac backend": native RBAC has no
workspace hierarchy, and the relationship model is deliberately not ported.

### APIExportPolicy: which workspace may bind an API?

Upstream serves `openfga.platform-mesh.io/v1alpha1` for its OpenFGA operator. The intent profiles disable that integration and use the compatibility `core.platform-mesh.io/v1alpha1` kind from the system export for their exact-path HTTPBin fixture. A separate grant controls each user's access to the bound resources.

```yaml
apiVersion: core.platform-mesh.io/v1alpha1
kind: APIExportPolicy
metadata:
  name: orchestrate.platform-mesh.io
spec:
  apiExportRef:
    name: orchestrate.platform-mesh.io
    clusterPath: root:providers:httpbin-provider
  allowPathExpressions:
    - ":root:orgs:org-a"
```

The PoC supports exact account workspace paths under `root:orgs`. Wildcard path
expressions are rejected. The supplied [provider policy](provider-policy.yaml)
lists all four fixture workspaces explicitly. Unlike grants, policies are still
polled in the workspaces given by `--policy-workspace`.

This permission allows a workspace to bind the HTTPBin API. An APIBinding makes
the API available there; an `AuthorizationGrant` then controls a user's operations
on its resources. Removing binding eligibility does not remove existing bindings
or revoke user grants. Provider maximal permission policies remain an additional
kcp restriction; their behavior requires the separate validation described below.

## 4. Follow an account through the system

1. **An administrator creates an Account.** Account/workspace provisioning still
   uses the existing platform controllers.
2. **The account operator publishes creator intent.** With
   `--authorization-intent-enabled`, it creates a grant named `creator` in the new
   account workspace, giving `Account.spec.creator` the `owner` role.
3. **The authorization controller sees the grant.** It watches grants in every
   workspace that binds `core.platform-mesh.io`, through that export's endpoint
   slice. The grant's logical cluster is the projection target. It installs a
   finalizer before writing anything.
4. **The selected backend applies the grant.** The controller reports the result
   in status. The Account becomes Ready after the creator grant reconciles. The
   operator then records an annotation, so a creator grant deleted later is not
   recreated.
5. **Owners manage further access.** Through iam-service (grants backend) or
   kubectl, an owner adds and removes grants in the account workspace.
6. **The user sends requests to kcp.** kcp evaluates the configured authorization
   chain; the user never calls the projection controller to access a resource.
7. **Deletion revokes.** Deleting a grant removes its permissions. When the
   Account is deleted, the account operator first deletes every grant in its
   workspace and waits until the controller has released them, and only then
   lets its workspace subroutine delete the workspace.

## 5. What each backend does

|                    | Native RBAC                                                                        | OpenFGA                                                                                                          |
| ------------------ | ---------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| Stored projection  | A ClusterRole and ClusterRoleBinding per grant UID, in the grant's workspace.      | A grant assignment and role relationship per grant UID, in the dedicated `platform-mesh-authz-poc` store.        |
| Request checks     | kcp evaluates native RBAC. No FGA authorization webhook is deployed or registered. | kcp calls the separately deployed webhook, which maps the requested operation to a role check in FGA.            |
| Overlapping grants | Each binding has independent ownership.                                            | Each grant has its own relationship object.                                                                      |
| `member`           | Local to the workspace.                                                            | Local to the workspace.                                                                                          |
| `owner`            | Local to the workspace.                                                            | Inherited by descendant workspaces, through a parent relationship taken from the account's own AccountInfo.     |

## 6. Main code changes and why

Paths below are relative to the monorepo root.

| Code | What to show |
| --- | --- |
| [Grant API](../../../apis/core/v1alpha1/authorizationgrant_types.go) | Subject and role only; the workspace is the scope and deletion is revocation. |
| [Account reconciliation](../../../operators/account-operator/internal/controller/account_controller.go) and [creator intent](../../../operators/account-operator/pkg/subroutines/authorizationintent/authorization_intent.go) | The opt-in final step publishes the creator grant into the account workspace. Finalization runs in reverse order, so grants are revoked while the workspace exists. |
| [Projector command](cmd/authz.go), [grant controller](internal/authz/controller.go) and [reconciler](internal/authz/reconcile.go) | The standalone process watches grants across workspaces, applies them and writes status. |
| [RBAC rules](internal/authz/rbac.go), [OpenFGA model](internal/authz/fga.go) and [check webhook](internal/authz/webhook.go) | Two implementations of the same role catalog. Only the OpenFGA profile serves a check webhook. |
| [iam-service role assignment backend](../../../services/iam-service/pkg/roleassignments/roleassignments.go) | `--access-backend=roleassignments` writes RoleAssignment resources; invitations are shared with the FGA backend. |
| [Provider binding rules](internal/authz/policy.go) | Exact workspace paths determine eligibility to bind a provider export. |
| [Tilt groups](../../tilt/groups.Tiltfile) and [PoC components](../../tilt/components/authz-poc/Tiltfile) | The baseline selects the upstream OpenFGA operator and webhook. The two experimental groups select the standalone projector. |
| [Validation runner](internal/authz/validation.go) and [scenarios](cases-openfga.json) | Compare the API response with the access review and record the result for each scenario. |

## 7. What exactly do we test and compare?

There are three profiles:

| Profile          | Purpose                                                                                                                                    |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `authz-baseline` | Legacy authorization writers and webhook in the same headless setup. Its two cases check creator access and denial for an unassigned user. |
| `authz-openfga`  | New grant intent, independent projection and the experimental FGA model/webhook.                                                           |
| `authz-rbac`     | The same grant intent projected into native RBAC, without OpenFGA or its webhook.                                                          |

The two intent profiles share eleven scenarios. One scenario deliberately has a
different expectation, because owner inheritance is not ported to RBAC:

| Scenario                       | OpenFGA expectation                                    | RBAC expectation                               |
| ------------------------------ | ------------------------------------------------------ | ---------------------------------------------- |
| Local member grant             | Read AccountInfo allowed.                              | Same.                                          |
| Member HTTPBin create          | Denied.                                                | Same.                                          |
| Local owner grant              | Read AccountInfo allowed.                              | Same.                                          |
| Owner HTTPBin create           | Allowed.                                               | Same.                                          |
| Member grant management        | Member cannot create a grant.                          | Same.                                          |
| Owner grant management         | Owner can create a grant (server-side dry run).        | Same.                                          |
| Sibling isolation              | A grant in org-a gives no access to org-b.             | Same.                                          |
| Member not inherited           | A member of org-a has no access to account-a.          | Same.                                          |
| Overlapping member grant       | A second grant also supplies access.                   | Same.                                          |
| Revoke first member grant      | Deleting it leaves access through the second grant.    | Same.                                          |
| Revoke last member grant       | Deleting it denies access.                             | Same.                                          |
| Owner inheritance              | An owner of org-a can read account-a.                  | Denied; recorded as an expected limitation.    |

`task authz-poc:demo` waits for the actual HTTPBin schema, provisions the fixture
accounts and API bindings, collects runtime evidence, resets runner-owned grants,
then executes the profile's [scenario file](cases-rbac.json).

The administrator creates and deletes grants in the account workspaces. Resource
probes use synthetic ordinary users with `system:authenticated`, without
`system:masters`. Each case compares:

1. **An actual API operation:** usually reading AccountInfo, or a server-side
   dry-run create of an HTTPBin or grant. Dry run exercises API authorization
   without creating anything.
2. **An authorization review for the same operation and identity:** normally
   SelfSubjectAccessReview. If that user cannot submit it, the administrator
   submits an exact-subject SubjectAccessReview in the same target workspace;
   the report records this fallback.

Separate experiment scripts exercise FGA outage, projection interruption, replay
into an empty FGA store, and Account deletion/recreation. They are validation
tools retained for the PoC, with no successful live results assumed.

## 8. What is breaking, and what remains coupled?

The grant API changed shape compared with the first PoC iteration, and the
lifecycle flag defaults to off. Existing Account or AccountInfo schemas were not
changed. **Selecting the PoC changes authorization semantics and deployment
composition**, so it is intended for fresh clusters rather than an upgrade of an
existing installation.

| Change when selecting an intent profile                          | Compatibility consequence                                                                                                       |
| ---------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| Creator access becomes a local `owner` grant.                    | On RBAC, ownership of an organization does not reach its child accounts; each child account's creator owns that account.       |
| Fixed roles and canonical User subjects form the shared subset.  | Arbitrary policies, group/service-account grants, expiry and identity-provider mappings need further contracts.                 |
| iam-service's grants backend manages Account roles only.         | Namespace-level roles return an error on that backend.                                                                          |
| Only exact APIExportPolicy paths are projected.                  | Wildcard policies from a broader implementation cannot be used unchanged.                                                       |
| The PoC uses a dedicated FGA store/model or new native bindings. | Existing FGA tuples are not imported. Backend replacement for a live installation needs migration work.                         |
| UI services and Keycloak are omitted from the intent profiles.   | The iam-service role assignment backend is unit-tested, not deployed in these profiles.                                                  |

What we have decoupled is the **account authorization write path**: the account
lifecycle and, with the grants backend, iam-service publish intent instead of
writing FGA tuples, and can wait for backend-neutral status. The native profile
runs without the FGA engine or an authorization webhook. Upstream still manages
the shared webhook CA.

Search/access-list queries in iam-service still read grants rather than asking
the engine for effective access, so inherited ownership is not listed on a child
account. There is no general authorization query API or dynamic role catalog yet.
The standalone PoC binary includes both adapters. The grant API still assumes
Platform Mesh Accounts and kcp workspaces.
