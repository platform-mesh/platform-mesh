# Authorization modularization PoC

Upstream already separates the Keycloak and OpenFGA operators and can run the account operator with either component disabled. This PoC tests a narrower question. Can the account operator and iam-service express who should have access to an account workspace through one `AuthorizationGrant` API, and can independent RBAC and OpenFGA implementations enforce the same grant?

For a plain-language detailed explanation of the code and PoC, see [WALKTHROUGH.md](WALKTHROUGH.md).

## What is implemented

- Experimental `core.platform-mesh.io/v1alpha1` AuthorizationGrant with an
  immutable User subject and `owner`/`member` role. It lives in the account
  workspace it governs; deleting it revokes it.
- Opt-in account initialization/termination through intent. The creator gets a
  `creator` owner grant in the new account workspace. It is created once, not
  recreated after deletion, and all grants in the workspace are revoked before
  workspace termination.
- Standalone PoC projector (`authz-controller`) with RBAC and OpenFGA projections.
  It watches grants across all workspaces through the `core.platform-mesh.io`
  APIExport endpoint slice. In the FGA profile the projection controller and
  authorization webhook run as separate deployments, permitting projection
  interruption experiments.
- A grant-backed iam-service access backend (`--access-backend=roleassignments`), so role
  assignments made through iam-service become grants instead of FGA tuples.
- UID-based projection ownership, overlapping grants, retry after an unknown FGA
  write outcome, and cleanup finalizers.
- Exact-path APIExportPolicy projection. Binding eligibility controls future API
  bindings; resource permissions have a separate lifecycle.
- Explicit headless Tilt profiles and a Go runner that compares actual API access
  with kcp access reviews and writes JSON, Markdown and JUnit evidence.

The baseline uses upstream’s `authz` Tilt group. Both intent profiles use the upstream feature toggles to omit Keycloak and the standard OpenFGA permission writers. The OpenFGA intent profile adds the OpenFGA server and the PoC check webhook. The RBAC profile uses kcp’s native authorizer.

## Contract used for the PoC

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

The resource lives in the account workspace whose **contents** it governs, for
example `root:orgs:org-a`. Permissions on the Account object in its parent
workspace are governed independently by that parent's grants. Grants outside an
account workspace (no `AccountInfo`, e.g. `root:orgs`) are not projected.

| Role   | Permissions                                                                                                                              |
| ------ | ---------------------------------------------------------------------------------------------------------------------------------------- |
| member | Workspace entry; get/list/watch AccountInfo, child Accounts, grants and HTTPBins; IAM verbs `get_iam_roles`, `get_iam_users`             |
| owner  | Member permissions plus create/update/patch/delete HTTPBins, child Accounts and grants; IAM verb `manage_iam_roles`                     |

Both roles can create self access reviews. Neither permits RBAC management or
secret access. The roles match iam-service's Account roles, and iam-service's
caller checks (SSARs with its IAM verbs) are answered by either backend.

On OpenFGA `owner` is inherited by descendant workspaces, as in the upstream
model; `member` is local. Native RBAC has no workspace hierarchy, so both roles
are local there; an RBAC owner grant reports this in its `Reconciled` message.
Grants are additive: deleting one grant does not remove access independently
supplied by another.

Status `Reconciled=True` means backend projection matches the current desired
state.

## Run

Run from the monorepo root to deploy RBAC-Setup:

```sh
task authz-poc:up PROFILE=authz-rbac
```

The up task uses the dedicated kind context `kind-platform-mesh-authz-rbac`.
Repeat the procedure with `authz-openfga` and `authz-baseline` in separate fresh
clusters. The shared Tilt credential export is refreshed by the active deployment;
the evidence collector verifies that it matches the requested profile's cluster.
Run one profile at a time because Tilt's credential export and local build paths
are shared. The kind node also publishes host port 31000, so stop the previous profile’s node before starting another. To repeat from an entirely fresh cluster, remove only the dedicated
PoC cluster you intend to recreate; the up task does not delete existing clusters.

Once infrastructure and the HTTPBin provider are ready, use another terminal to start RBAC demo:

```sh
task authz-poc:demo PROFILE=authz-rbac
```

`demo` first waits for the provider export to publish HTTPBin, then provisions
two organizations, a child account and a nested account and fixture namespaces,
explicitly binds the HTTPBin API into the organization workspaces and waits for
those APIBindings to become Bound, then resets only runner-owned grants and
executes the scenario file.

The default `cases-rbac.json` and `cases-openfga.json` exercise local access,
HTTPBin write boundaries, grant management by owners only, organization and
member isolation, overlapping grants, revocation by deletion and owner
inheritance. The baseline
creates `org-a` as the ordinary identity `creator` so admission records the same user the runner probes. It records upstream creator and unassigned-user behavior.

The harness submits requests using synthetic users with `system:authenticated`;
it never forwards `system:masters`. It prefers SelfSubjectAccessReview. If a
revoked identity cannot create that review, it records the distinction and submits
an exact-subject SubjectAccessReview through the same target workspace as the
administrator.

To start OpenFGA setup and demo run:

```sh
task authz-poc:up PROFILE=authz-openfga
task authz-poc:demo PROFILE=authz-openfga EVIDENCE=contrib/poc/authz/results/fga-run-1
task authz-poc:report EVIDENCE=contrib/poc/authz/results/fga-run-1
```

Each run writes JSON, Markdown and JUnit reports containing scenario outcomes, grant conditions and duration.

## Failure and lifecycle experiments

After fixtures exist, these commands operate only on the dedicated profile's
cluster and preserve their evidence under `results/<profile>-<experiment>`:

```sh
task authz-poc:experiment PROFILE=authz-openfga EXPERIMENT=outage
task authz-poc:experiment PROFILE=authz-openfga EXPERIMENT=restart
task authz-poc:experiment PROFILE=authz-openfga EXPERIMENT=rebuild
task authz-poc:experiment PROFILE=authz-rbac EXPERIMENT=restart
task authz-poc:experiment PROFILE=authz-rbac EXPERIMENT=recreate
```

- `outage`: stop FGA, verify denial and independent administrator access, restore
  FGA and verify recovery. A trap restores the deployment on failure.
- `restart`: stop projection while checks remain available, delete a grant,
  demonstrate pending projection, restart and verify effective revocation.
- `rebuild`: replay persisted intent into a new empty PoC FGA store and repoint
  the check process; restore original process arguments afterwards. This is an
  engine reconstruction experiment, not a backend-switch migration.
- `recreate`: provision a disposable account, grant access, delete it, recreate
  the same name with a new UID and verify the former user's access does not return.

## Local verification and generation

```sh
task authz-poc:test
task test-account-operator
go build -o /tmp/authz-poc ./contrib/poc/authz/cmd
```

The account operator generates the grant CRD and APIResourceSchema from the shared Go API. Use `task generate-account-operator` and `task generate-platform-mesh-operator` when changing the contract.
