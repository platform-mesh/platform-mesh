# Authorization modularization PoC walkthrough

The PoC asks: **can account lifecycle code describe the access it needs without
knowing whether OpenFGA or native RBAC will enforce it?**

It introduces a small authorization intent API, runs its reconciliation in a
separate process, and checks access through real kcp requests. IAM, invitations
and UI workflows are outside this experiment. Each profile uses a fresh
deployment; moving existing permissions between backends is outside its scope.

## 1. The main change

Upstream runs the OpenFGA lifecycle and Keycloak lifecycle in separate operators. With the PoC enabled, the account operator publishes an `AuthorizationGrant`. The
grant describes a user, an account, a role and whether the grant is active. A
separate `authz-controller` translates it into the selected backend.

```mermaid
flowchart LR
    Producer["Account lifecycle or trusted administrator"] --> Intent["AuthorizationGrant in kcp"]
    Intent --> Controller["authz-controller"]
    Controller --> RBAC["Native roles and bindings"]
    Controller --> FGA["OpenFGA relationships"]
    Controller --> Status["Grant status"]
    Status --> Producer
```

Each deployment selects one backend. The diagram shows the two implementations
available for comparison.

Trusted administrators and the account operator write grant intent. The
authorization controller owns its backend projection and status. Intent profiles
omit the legacy authorization writers so two implementations do not compete to
manage the same permissions.

Here, **projection** means translating a stored grant into the permissions the
backend understands. **Reconciliation** means repeatedly checking that those
permissions match the grant, including after retries or revocation.

## 2. What is a boundary here?

| Boundary                                 | Agreement in this PoC                                                                                                      |
| ---------------------------------------- | -------------------------------------------------------------------------------------------------------------------------- |
| Account lifecycle → authorization module | Write `AuthorizationGrant`; observe its reconciliation status. Lifecycle code does not choose FGA tuples or RBAC bindings. |
| API access → authorization decision      | Send an ordinary request to kcp. In the FGA profile, kcp calls the authorization webhook using `SubjectAccessReview`.      |
| Provider → API consumer                  | `APIExportPolicy` describes which workspaces may bind a provider's API.                                                    |

For example, “reader may read this account's contents” is intent. The name of an
FGA relation or a generated ClusterRoleBinding is an implementation detail owned
by the authorization module.

## 3. Which KRM contracts exist?

The PoC adds **one new resource kind**, `AuthorizationGrant`. It also gives an
existing resource, `APIExportPolicy`, a limited backend-independent implementation.

### AuthorizationGrant: who should have access?

Example: a trusted administrator creates this object in `root:orgs`, alongside
the `Account` named `org-a`.

```yaml
apiVersion: core.platform-mesh.io/v1alpha1
kind: AuthorizationGrant
metadata:
  name: example-reader
spec:
  accountRef:
    name: org-a
    uid: REPLACE_WITH_ACCOUNT_UID
  subject:
    kind: User
    name: reader
  roleRef: account-reader
  propagation: Local
  state: Active
```

| Field                                  | Meaning and reason                                                                                                                           |
| -------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------- |
| `accountRef.name` and `accountRef.uid` | Identify the Account in the grant's workspace. The UID prevents an old grant from authorizing a new Account that reuses its name.            |
| `subject`                              | A canonical authenticated username. The PoC supports `User`; identity mapping from OIDC claims or invitation emails is not implemented here. |
| `roleRef`                              | Either `account-reader` or `account-editor`. These are fixed names defined in code, rather than references to Role custom resources.         |
| `propagation`                          | `Local` applies to this account workspace. `Descendants` requests access to this workspace and its descendants. Backend support differs.     |
| `state`                                | `Active` requests access; `Revoked` requests its removal.                                                                                    |

The role catalog for the PoC is deliberately small:

| Role             | Resource permissions                                                                 |
| ---------------- | ------------------------------------------------------------------------------------ |
| `account-reader` | Read AccountInfo, immediate child Account objects and HTTPBins using get/list/watch. |
| `account-editor` | Reader permissions plus create/update/patch/delete HTTPBins.                         |

The native rules also include workspace entry and self access reviews. Neither
role grants Account mutation, permission management, RBAC management or secrets.
An editor is not an account administrator. HTTPBin is the example provider API
used to test a meaningful read/write distinction.

The controller writes status, for example:

```yaml
status:
  workspace: RESOLVED_LOGICAL_CLUSTER_ID
  observedGeneration: 1
  conditions:
    - type: Reconciled
      status: "True"
      reason: Reconciled
      observedGeneration: 1
      lastTransitionTime: "2026-11-10T14:04:04Z"
```

The resolved workspace records where cleanup must happen. A matching generation
and `Reconciled=True` mean the controller applied the current requested state.
For a revoked grant, successful reconciliation means its permissions were
removed.

Unsupported inheritance in RBAC produces `Reconciled=False` with reason
`UnsupportedCapability`. It does not silently convert the request into a local
grant.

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
lists all four fixture workspaces explicitly.

This permission allows a workspace to bind the HTTPBin API. An APIBinding makes
the API available there; an `AuthorizationGrant` then controls a user's operations
on its resources. Removing binding eligibility does not remove existing bindings
or revoke user grants. Provider maximal permission policies remain an additional
kcp restriction; their behavior requires the separate validation described below.

## 4. Follow an account through the system

1. **An administrator creates an Account.** Account/workspace provisioning still
   uses the existing platform controllers.
2. **The account operator publishes creator intent.** With
   `--authorization-intent-enabled`, it creates a deterministic
   `bootstrap-<Account UID>` grant for `Account.spec.creator`: local editor access.
3. **The authorization controller resolves the target.** It checks the Account
   UID, finds the generated workspace, and records the target before writing
   backend permissions. It also installs cleanup ownership and a finalizer.
4. **The selected backend applies the grant.** The controller reports the result
   in status. The Account becomes Ready after the current grant generation reconciles.
5. **The user sends requests to kcp.** kcp evaluates the configured authorization
   chain; the user never calls the projection controller to access a resource.
6. **Revocation changes intent.** The controller removes that grant's permissions.
   On deletion the account operator’s finalizer waits for revocation before its workspace subroutine deletes the workspace.

## 5. What each backend does

|                        | Native RBAC                                                                        | OpenFGA                                                                                                         |
| ---------------------- | ---------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| Stored projection      | A ClusterRole and ClusterRoleBinding per grant UID, in the target workspace.       | A grant assignment and permission relationship per grant UID, in the dedicated `platform-mesh-authz-poc` store. |
| Request checks         | kcp evaluates native RBAC. No FGA authorization webhook is deployed or registered. | kcp calls the separately deployed webhook, which maps the requested operation to a role check in FGA.           |
| Overlapping grants     | Each binding has independent ownership.                                            | Each grant has its own relationship object.                                                                     |
| Local propagation      | Supported.                                                                         | Supported.                                                                                                      |
| Descendant propagation | Explicitly unsupported by this adapter.                                            | Implemented using parent workspace relationships and explicit descendant roles.                                 |

## 6. Main code changes and why

Paths below are relative to the monorepo root.

| Code | What to show |
| --- | --- |
| [Grant API](../../../apis/core/v1alpha1/authorizationgrant_types.go) | The subject, immutable Account reference, portable role, propagation and desired state. |
| [Account reconciliation](../../../operators/account-operator/internal/controller/account_controller.go) and [creator intent](../../../operators/account-operator/pkg/subroutines/authorizationintent/authorization_intent.go) | The opt-in final step publishes the creator grant. Finalization runs in reverse order so access can be revoked while the workspace exists. |
| [Projector command](cmd/authz.go) and [reconcile loop](internal/authz/reconcile.go) | The standalone process resolves the Account UID and workspace, applies the grant and writes status. |
| [RBAC rules](internal/authz/rbac.go), [OpenFGA model](internal/authz/fga.go) and [check webhook](internal/authz/webhook.go) | Two implementations of the same role catalog. Only the OpenFGA profile serves a check webhook. |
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

The two intent profiles share ten scenarios. Two additional scenarios deliberately
have different expectations for descendant propagation:

| Scenario                  | OpenFGA expectation                                        | RBAC expectation                                       |
| ------------------------- | ---------------------------------------------------------- | ------------------------------------------------------ |
| Local reader grant        | Read AccountInfo allowed.                                  | Same.                                                  |
| Reader HTTPBin create     | Denied.                                                    | Same.                                                  |
| Local editor grant        | Read AccountInfo allowed.                                  | Same.                                                  |
| Editor HTTPBin create     | Allowed.                                                   | Same.                                                  |
| Grant management denial   | Editor cannot read a grant in the tested target workspace. | Same.                                                  |
| Sibling isolation         | Local grant on org-a gives no access to org-b.             | Same.                                                  |
| Descendant isolation      | Local grant on org-a gives no access to account-a.         | Same.                                                  |
| Overlapping reader grant  | A second grant also supplies access.                       | Same.                                                  |
| Revoke first reader grant | Access remains through the second grant.                   | Same.                                                  |
| Revoke last reader grant  | Access is denied.                                          | Same.                                                  |
| Descendants grant         | Grant reconciles; access to org-a is allowed.              | Grant is rejected as unsupported; access stays denied. |
| Access below that grant   | Access to account-a is allowed.                            | Access to account-a is denied.                         |

`task authz-poc:demo` waits for the actual HTTPBin schema, provisions the fixture
accounts and API bindings, collects runtime evidence, resets runner-owned grants,
then executes the profile's [scenario file](cases-rbac.json).

The administrator changes grants. Resource probes use synthetic ordinary users
with `system:authenticated`, without `system:masters`. Each case compares:

1. **An actual API operation:** usually reading AccountInfo, or a server-side
   dry-run HTTPBin create. Dry run exercises API authorization without creating a
   workload.
2. **An authorization review for the same operation and identity:** normally
   SelfSubjectAccessReview. If that user cannot submit it, the administrator
   submits an exact-subject SubjectAccessReview in the same target workspace;
   the report records this fallback.

Separate experiment scripts exercise FGA outage, projection interruption, replay
into an empty FGA store, and Account deletion/recreation. They are validation
tools retained for the PoC, with no successful live results assumed.

## 8. What is breaking, and what remains coupled?

The new API is additive and the lifecycle flag defaults to off. Existing Account
or AccountInfo schemas were not changed by this PoC. **Selecting the PoC changes
authorization semantics and deployment composition**, so it is intended for fresh
clusters rather than an upgrade of an existing installation.

| Change when selecting an intent profile                          | Compatibility consequence                                                                                                                                  |
| ---------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Creator access becomes a local `account-editor` grant.           | It is narrower than legacy ownership/admin behavior. It does not grant Account creation, permission administration or implicit descendant access.          |
| Inheritance must be requested explicitly.                        | Existing assumptions that parent access automatically reaches child workspaces need to change. The current RBAC adapter cannot satisfy Descendants intent. |
| Fixed roles and canonical User subjects form the shared subset.  | Arbitrary policies, group/service-account grants, expiry and identity-provider mappings need further contracts.                                            |
| Only exact APIExportPolicy paths are projected.                  | Wildcard policies from a broader implementation cannot be used unchanged.                                                                                  |
| The PoC uses a dedicated FGA store/model or new native bindings. | Existing FGA tuples are not imported. Backend replacement for a live installation needs migration work.                                                    |
| IAM, invitations and UI services are omitted.                    | This composition demonstrates core behavior rather than compatibility with those workflows.                                                                |

What we have decoupled is the **tested account authorization lifecycle**: it
publishes intent instead of writing FGA tuples, and can wait for backend-neutral
status. The native profile runs without the FGA engine or an authorization webhook. Upstream still manages the shared webhook CA.

IAM's direct engine access, search/access-list queries, invitation integration and
other writers are not converted by this PoC; they are excluded from its
intent profiles. There is no general authorization query API or dynamic role
catalog yet. The standalone PoC binary includes both adapters. The new grant API
still assumes Platform Mesh Accounts and kcp workspaces.
