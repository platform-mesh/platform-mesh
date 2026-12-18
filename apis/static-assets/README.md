# static-assets

Central home for the kcp and Kubernetes manifests the platform-mesh components
ship. Every directory exposes a `Resources embed.FS` through an `embed.go`, so
components and their tests embed from here instead of keeping copies.

- `kcp/`: the manifests of the platform itself, which no component owns
  (the workspaces, the WorkspaceTypes of organizations, accounts and
  providers, the `system.platform-mesh.io` export), and `kcp.Tree`, the
  manifest tree of a whole installation: the platform plus the components
  below. Files in `kcp/` target `root`; each `NN-<name>/` subdirectory
  targets the workspace `<name>` and is applied in `NN` order.
- `components/<component>/`: what one component needs inside kcp, next to
  the `pmbootstrap.Component` that describes it (see `golang-commons/bootstrap`). The
  directories are laid out like `kcp/` and split by who installs them:
  - `init/`: the component's own objects in its workspace,
    `root:platform-mesh-system` (its APIExports with their schemas, endpoint
    slices and bindings, its webhooks). The component installs them itself
    with its `init` command, in an init container, using the kubeconfig it
    then runs with: admin of that workspace and of nothing else.
  - `manifests/`: what the installer of the platform applies when the
    component is switched on, because it reaches outside the component's
    workspace (a binding in `root:orgs`), is rendered with settings of the
    installation, or belongs to a component without a kcp kubeconfig of its
    own (a frontend, the provider-operator).
  - `base/`: what the installer applies whether the component is switched on
    or not (the APIs other components are built against).

  What a component adds to the platform's WorkspaceTypes (an initializer, an
  authentication configuration) is in its `component.go`, not in the type's
  manifest, so there are no "is component X on" conditions in the manifests.

  The WorkspaceTypes have no `defaultAPIBindings`. Which workspaces bind
  which APIExports is said by `APIBindingRule` objects in
  `root:platform-mesh-system`, which the account-operator applies to new and
  to existing workspaces. A component that wants its export bound brings a
  rule in `manifests/05-platform-mesh-system/apibindingrule-<name>.yaml`
  (in `manifests/`, so a component that is switched off brings none); the
  rules no component owns are in `kcp/05-platform-mesh-system/`. `05-` is a
  second visit of that workspace, late enough for the APIBindingRule API to
  be bound there.
- `features/<feature>/`: the kcp manifests applied when that feature toggle is
  enabled, laid out like `kcp/`.
- `k8s/`: Kubernetes manifests the operator applies to the runtime cluster.
- `resources/<component>/`: apigen output (APIExport + APIResourceSchemas) of
  each component, written by `task generate` in that component. The deployed
  copies under `components/` are curated by hand from these; their permission claims
  and identity are copied back into the generated export by
  `hack/sync-export-claims.sh` (also from `task generate`), so the two never
  drift. Edit claims only in the deployed copy.

Schema names are `v<yymmdd>-<hash>` where `<hash>` is derived from the schema
content (see `hack/apigen.sh`), so an unchanged API keeps its name.
