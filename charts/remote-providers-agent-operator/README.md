# remote-providers-agent-operator

Manages registration tokens and keeps delivered Platform Mesh kubeconfigs renewed

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Installation

Install remote-providers-agent-server and remote-providers-agent-operator in
the same namespace, one of their own: they share the registration token and
kubeconfig Secrets there, and both can read and write every Secret in it.

Install the remote-providers-agent-crds chart once, before them.

## Tenants

Create a Tenant for each Platform Mesh instance that may deliver kubeconfigs
to this cluster. Tenant names are at most 52 characters.

```yaml
apiVersion: remote.providers.platform-mesh.io/v1alpha1
kind: Tenant
metadata:
  name: acme
spec: {}
```

The operator creates the Tenant's registration token, in the Secret named by
`status.registrationTokenSecretRef`. Give the token to the Platform Mesh user,
who puts it in a Connection:

```sh
kubectl -n <namespace> get secret acme-registration-token \
  -o jsonpath='{.data.registrationToken}' | base64 -d
```

Each kubeconfig Platform Mesh delivers is kept in a Secret and shown as a
TenantConnection:

```sh
kubectl get tenantconnections -l remote.providers.platform-mesh.io/tenant=acme
```

- To rotate the token, delete its Secret. The operator creates a new one.
  Platform Mesh is refused until it is given the new token; existing
  TenantConnections keep working.
- To remove one connection, delete its TenantConnection, which deletes its
  kubeconfig Secret. Platform Mesh delivers it again within 30 minutes unless
  you also rotate the token.
- To offboard, delete the Tenant. Its token, TenantConnections and kubeconfig
  Secrets are deleted with it.

## The kcp URL is chosen by the tenant

The kubeconfig Platform Mesh delivers names the kcp it was sent from, and whoever holds
a Tenant's registration token can send any https URL. The operator calls that
URL to renew the token, and refuses loopback, private and link-local addresses
unless `operator.allowPrivateKCPAddresses` is set. Set it when the operator's
calls go through an egress proxy or kcp is on a private network, and restrict
destinations with a NetworkPolicy or at the proxy instead. The operator does
not start when `HTTPS_PROXY` is set and this value is not.

Your service operators use the same kubeconfig and get no such check. Limit
their egress, for example with a NetworkPolicy that denies your cluster's
private ranges.
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| crds.enabled | bool | `false` |  |
| deployment.replicas | int | `1` |  |
| deployment.specTemplate.annotations | object | `{}` |  |
| deployment.specTemplate.labels | object | `{}` |  |
| image.digest | string | `""` | Image digest (when set, overrides tag: registry/repository@digest). |
| image.registry | string | `"ghcr.io"` | Image registry. |
| image.repository | string | `"platform-mesh/platform-mesh/remote-providers-agent-operator"` | Image repository (without registry). |
| operator.allowPrivateKCPAddresses | bool | `false` | Allow connecting to kcp on private, loopback and link-local addresses. If your setup uses an HTTPS proxy, this value is required. If set, restrict egress with a NetworkPolicy instead. |
| operator.leaderElect | bool | `true` | Enable leader election so only one replica mints tokens at a time. Keep on in production; safe to leave on with replicas=1. |
| security.mountServiceAccountToken | bool | `true` |  |

## Overriding Values

The values in the `defaults:` section can be reused from other charts by using the lookup function "common.getKeyValue". It implements lookup on three levels:

1. Looks for `keyOverride` in the chart's values.yaml
2. Looks for `global.key` in the chart's or parent chart's values.yaml
3. Uses the `key` in the chart's values.yaml
4. Uses the `common.defaults.key` value from the table below.

1 has precedence over 2 over 3 over 4 respectively. This approach allows for individual charts to have minimal configuration, while still being able to override parameters locally.

Example
```
1) .Values.deployment.resources.limits.memoryOverride = 4096MB
2) .Values.global.deployment.resources.limits.memory = 2048MB
3) .Values.deployment.resources.limits.memory = 1024MB
4) .Values.common.defaults.deployment.resources.limits.memory = default 512MB
```
