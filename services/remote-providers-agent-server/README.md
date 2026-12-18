> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh - remote-providers-agent-server

## Description

remote-providers-agent-server runs on a remote provider's cluster and receives the kubeconfigs
Platform Mesh instances deliver for their Connections. It stores each one in a Secret;
[remote-providers-agent-operator](../../operators/remote-providers-agent-operator) does the
rest. It is installed with the chart
[charts/remote-providers-agent-server](../../charts/remote-providers-agent-server).

## Endpoints

- `GET /versions`: the protocol versions the server supports. No authentication.
- `PUT /v1/connections/{connectionID}`: writes the delivered kubeconfig into the connection's
  Secret.
- `DELETE /v1/connections/{connectionID}`: deletes it.

Both are idempotent. The caller authenticates with a short-lived JWT signed with a Tenant's
registration token and bound to the request's method, path and body. Errors are answered with a
fixed reason and message; the details go to the logs, with the request ID, and to the Tenant's
Events. The protocol, including a client, is in [`client`](client).

## Flags

| Flag | Default | |
|---|---|---|
| `--namespace` | | Namespace of the registration token and kubeconfig Secrets. Required. |
| `--tls-cert-file`, `--tls-key-file` | | TLS certificate and key, reloaded when they change. Leave both empty to serve plain HTTP behind a gateway or ingress that ends TLS. |
| `--listen` | `:8443` | Listen address. |
| `--path-prefix` | | Path prefix the endpoints are served under, for an ingress that keeps it. It must start with `/`. |
| `--enable-http2` | `false` | HTTP/2. |
| `--metrics-bind-address` | `:8080` | Metrics listen address. |
| `--health-probe-bind-address` | `:8081` | Health probe listen address. Ready once the server accepts connections. |
| `--log-level`, `--no-json` | `info`, `false` | Logging. |

## Development

Run from this directory:

- `task test`: unit tests.
- `task lint`: formatting and golangci-lint.

The handler also runs in-process against kcp in the integration tests
(`task tests:integration PKG=./integration/remoteproviders/...` from the repository root), and
in Tilt's `e2e` group, where provider-operator delivers to it over TLS.
