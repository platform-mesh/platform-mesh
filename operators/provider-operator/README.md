> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - provider-operator

## Description

provider-operator onboards providers into Platform Mesh. It is being split out of
[platform-mesh-operator](../platform-mesh-operator). platform-mesh-operator installs it as the
`provider-operator` service (`spec.services`, chart
[charts/provider-operator](../../charts/provider-operator)).

## kcp access

The operator works on kcp only. It reaches kcp through one kubeconfig, passed with
`--kcp-kubeconfig` (required), whose server points at `root:platform-mesh-system`.
platform-mesh-operator writes it into the `provider-operator-kubeconfig` Secret (see
`DefaultProviderConnections`); the chart mounts it at `/kcp-kubeconfig/kubeconfig`. The
cluster the operator runs in is used only for leader election.

The kubeconfigs the operator writes for providers point at the external kcp front-proxy,
`--provider-kubeconfig-server-url` (required). The chart sets it to
`https://kcp.api.<exposure.baseDomain>:<exposure.port>`, from the values platform-mesh-operator
supplies.

The kubeconfig is an admin one. The operator creates workspaces under `root:providers`, and
ServiceAccounts, cluster-admin bindings and tokens inside them. A scoped kubeconfig can't
grant that: in other workspaces, kcp authorizes a ServiceAccount of `root:platform-mesh-system`
as `system:kcp:serviceaccount:<logical cluster>:<namespace>:<name>`. Binding that identity
needs the logical cluster name of `root:platform-mesh-system`, which static manifests
don't know, and kcp's owner binding in new workspaces names the plain ServiceAccount user.

## API description

- **Provider** - a provider in kcp, created in any workspace that binds the
  `providers.platform-mesh.io` APIExport. The operator watches it through that APIExport's
  endpoint slice (`--providers-apiexport-endpointslice-name`). For each Provider it
  - creates the workspace `root:providers:<name>-<logical cluster>` of type `root:provider`;
  - creates the ServiceAccount `<name>-provider` in it, bound to cluster-admin;
  - writes a kubeconfig for that ServiceAccount into a Secret in the user's workspace
    (`spec.providerKubeconfigSecret`, default `default/<name>-provider-kubeconfig`), and
    renews its token after two thirds of `--provider-kubeconfig-token-expiration`.

  On deletion it deletes the Secret and the workspace. Status:

  | Condition         | True when                                                    |
  |-------------------|--------------------------------------------------------------|
  | `WorkspaceReady`  | the provider workspace exists and is Ready                   |
  | `KubeconfigReady` | the kubeconfig Secret holds an unexpired token for it        |
  | `Ready`           | both of the above; its message names what is missing         |

  `status.phase` follows the conditions, with the values platform-mesh-operator used:
  `Pending` before the workspace is reconciled, `ProvisioningWorkspace`,
  `ProvisioningKubeconfig`, `Ready`, and `Deleting`.

- **Connection** - a connection to a remote provider's cluster, in a Provider Workspace
  in kcp, served by its own APIExport, `connections.providers.platform-mesh.io`.
  The operator watches it through that APIExport's endpoint slice
  (`--connection-apiexport-endpointslice-name`). The reconciler delivers a kubeconfig for
  the referenced ServiceAccount to the provider's remote-providers-agent-server. The kcp URL
  in that kubeconfig is `--connection-kcp-external-url`, by default
  `--provider-kubeconfig-server-url`. The provider renews the token itself, so the
  ServiceAccount needs `create` on `serviceaccounts/token` for its own name. The
  `TokenRenewalAllowed` condition shows whether it has it.
  On by default; `--controllers-connection-enabled=false` turns it off.

## Status

- `ManagedProvider` is not reconciled here, and the API is going away. platform-mesh-operator
  keeps reconciling ManagedProviders, also where this operator runs: the ManagedProvider
  controller creates the Provider and waits for it to be `Ready`, whichever operator
  reconciles it.
- platform-mesh-operator still has its legacy Provider controller, off by default
  (`--controllers-provider-enabled`). Only one of the two may run: to go back to the
  legacy controller, disable the `provider-operator` service and start
  platform-mesh-operator with `--controllers-provider-enabled=true`. With Tilt,
  `--without=provider-operator` does both.

## Getting started

- For running and building the operator, please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file.
- `go run . operator --help` lists the flags.

## Requirements

provider-operator requires an installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](../../CONTRIBUTING.md) file in this repository for instructions on how to contribute to platform-mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
