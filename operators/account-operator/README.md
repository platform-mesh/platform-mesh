> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - account-operator

## Description

The platform-mesh account-operator manages the core Account resource which is a grouping entity in platform-mesh. It manages a related Namespace and will instantiate additional configured resources in its owned Namespace.

## Features
- Account Namespace management
- Instantiation of Account Resource in Namespace
- Support for Spreading Reconciles to improve performance on operator restart****
- Validating webhook to ensure that immutable information is not changed
- Cleanup on Account deletion including namespace cleanup

The [access virtual workspace](virtual-workspace), which answers which accounts a user can access, lives in this directory as a separate module with its own image and chart.

## APIBindings from rules

The account-operator also decides which APIs the workspaces of the platform bind. The WorkspaceTypes carry no `defaultAPIBindings`; `APIBindingRule` objects in `root:platform-mesh-system` say which workspaces bind which APIExports:

```yaml
apiVersion: core.platform-mesh.io/v1alpha1
kind: APIBindingRule
metadata:
  name: terminal
spec:
  selector:                       # terms are ORed, the fields of a term ANDed
  - workspaceTypes:               # the type or a type that extends it
    - {name: org, path: root}
    - {name: account, path: root}
  # - paths: ["root:providers:*"]           # exact, :* children, :** subtree
  # - labelSelector: {matchLabels: {...}}   # labels of the workspace's APIBinding of bindings.core.platform-mesh.io
  bindings:
  - export: {name: terminal.platform-mesh.io, path: root:platform-mesh-system}
    # permissionClaims: {policy: Listed, claims: [...]}   default: AcceptAll
    # replaces: [{name: old-export, path: ...}]
  required: true                  # hold new workspaces until it is bound
```

- **Which workspaces.** A workspace is managed once it binds `bindings.core.platform-mesh.io`. The types `org`, `account` and `provider` extend the WorkspaceType `root:bindings`, whose initializer this operator serves: a new workspace stays in `Initializing` until it has that binding and every binding of a matching `required` rule. `root:orgs` and `root:providers` are created before the operator runs and get the binding from the install tree; any other workspace can be enrolled by creating the binding in it. Workspaces from before this mechanism are enrolled by the `bindings-enrolment` step of the platform-mesh-operator.
- **Existing workspaces.** Rules are applied to every managed workspace, not only to new ones. A changed rule reaches a workspace within `--bindings-resync` (30s).
- **Names.** Managed APIBindings are named after their APIExport. A binding under another name, such as the `core.platform-mesh.io-apyj6` kcp gave default bindings, is replaced: the operator creates the binding with the plain name and deletes the old one with `deletionPolicy: WaitForSuccessor`, so kcp hands the stored objects over. `--bindings-normalize-names=false` leaves names alone.
- **What is never done.** A binding no rule asks for any more is not deleted, because that would delete the objects of its APIs. It gets the annotation `bindings.core.platform-mesh.io/stale: "true"`.
- **Where to look.** There is no object per workspace that reports on its bindings; the APIBindings say it themselves. A managed one has the label `bindings.core.platform-mesh.io/managed: "true"` and names the rules that ask for it in the annotation `bindings.core.platform-mesh.io/rules`. A rule has the conditions `Valid` and `ExportsFound`; the latter is `False` when the rule names an APIExport that does not exist, which no APIBinding can say.
- **Labels.** A `labelSelector` selects on the labels of the workspace's APIBinding of `bindings.core.platform-mesh.io`. Whoever may write APIBindings in a workspace can set them, so do not select by label for an APIExport the users of the workspace must not be able to bind.

The controllers are in [`pkg/bindings`](pkg/bindings) and run in the operator process (`--bindings-enabled`, on by default). They need a kcp identity that can reach every workspace, which the default installation gives the operator. With `componentsInit`, where the operator's identity is limited to `root:platform-mesh-system`, they cannot work.

## Getting started

- For running and building the account-operator, please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file in this repository.
- To deploy the account-operator to kubernetes, please refer to the [helm-charts](https://github.com/platform-mesh/helm-charts) repository.

## Releasing

The release is performed automatically through a GitHub Actions Workflow.

All the released versions will be available through access to GitHub (as any other Golang Module).

## Requirements

The account-operator requires a installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Security / Disclosure
If you find any bug that may be a security problem, please follow our instructions at [in our security policy](https://github.com/platform-mesh/extension-manager-operator/security/policy) on how to report it. Please do not create GitHub issues for security-related doubts or problems.

## Contributing

Please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file in this repository for instructions on how to contribute to platform-mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
