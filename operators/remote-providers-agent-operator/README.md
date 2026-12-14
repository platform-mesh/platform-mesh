> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - remote-providers-agent-operator

## Description

remote-providers-agent-operator runs on a remote provider's cluster, next to
[remote-providers-agent-server](../../services/remote-providers-agent-server). Together they
let Platform Mesh instances deliver kubeconfigs to the provider's cluster. It is installed with
the chart [charts/remote-providers-agent-operator](../../charts/remote-providers-agent-operator),
whose README explains how to manage Tenants.

It reconciles the cluster-scoped `remote.providers.platform-mesh.io/v1alpha1` resources
(types in `go.platform-mesh.io/apis/providers/remote/v1alpha1`):

- **Tenant** - a Platform Mesh instance allowed to deliver kubeconfigs. The operator creates
  its registration token in the Secret `<name>-registration-token` and reports it in
  `status.tokenID` and `status.registrationTokenSecretRef`. Deleting the Secret rotates the
  token.
- **TenantConnection** - one per kubeconfig Secret the server writes. The operator creates and
  deletes it with the Secret, renews the token in the kubeconfig through TokenRequest against
  kcp before it expires, and reports `status.phase` (`Active`, `Revoked`) and the `Renewed`
  condition. Deleting a TenantConnection deletes its Secret.

All Secrets live in the namespace given with `--namespace`, which must be the server's too.

## Flags

| Flag | Default | |
|---|---|---|
| `--namespace` | | Namespace of the registration token and kubeconfig Secrets. Required. |
| `--leader-elect` | `true` | Leader election. |
| `--allow-private-kcp-addresses` | `false` | Renew tokens against kcp on loopback, private and link-local addresses. Tenants choose the kcp URL; set it only behind an egress proxy or for a kcp on a private network, and restrict destinations with NetworkPolicy or at the proxy. |
| `--metrics-bind-address` | `:8080` | Metrics listen address. |
| `--health-probe-bind-address` | `:8081` | Health probe listen address. |
| `--log-level`, `--no-json` | `info`, `false` | Logging. |

## Development

Run from this directory:

- `task test`: unit tests.
- `task lint`: formatting and golangci-lint.
- `task generate`: deepcopy code and the CRDs in `config/crd`. `hack/charts/sync-crds.sh` copies
  them into the `remote-providers-agent-crds` chart.

The controllers also run in-process against kcp in the integration tests
(`task tests:integration PKG=./integration/remoteproviders/...` from the repository root), and
in Tilt's `e2e` group, on Platform Mesh's own runtime cluster.
