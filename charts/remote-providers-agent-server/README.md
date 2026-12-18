# remote-providers-agent-server

Receives the kubeconfigs that Platform Mesh instances deliver to this cluster

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Installation

Install remote-providers-agent-server and remote-providers-agent-operator in
the same namespace, one of their own: they share the registration token and
kubeconfig Secrets there, and both can read and write every Secret in it.

Install the remote-providers-agent-crds chart once, before them.
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| crds.enabled | bool | `false` |  |
| deployment.replicas | int | `1` |  |
| deployment.specTemplate.annotations | object | `{}` |  |
| deployment.specTemplate.labels | object | `{}` |  |
| httpRoute | object | `{"enabled":false,"filters":[],"hostnames":[],"namespace":"","parentRefs":[],"referenceGrant":{"enabled":false,"fromNamespace":""}}` | Optional Gateway API HTTPRoute exposing the server through a Gateway you supply. It matches pathPrefix. TLS ends at the Gateway: set tls.enabled=false so the Pod serves plain HTTP, or add a BackendTLSPolicy yourself to keep TLS to the Pod. |
| httpRoute.filters | list | `[]` | Optional filters (e.g. URLRewrite, RequestHeaderModifier). |
| httpRoute.hostnames | list | `[]` | Hostnames the route matches. Leave empty to match any host on the selected Gateway listener. |
| httpRoute.namespace | string | `""` | Namespace to create the HTTPRoute in. Empty means the release namespace. Set it when the Gateway only accepts routes from its own namespace, and enable referenceGrant. |
| httpRoute.parentRefs | list | `[]` | Gateways the route attaches to. |
| httpRoute.referenceGrant | object | `{"enabled":false,"fromNamespace":""}` | ReferenceGrant letting an HTTPRoute in another namespace use this chart's Service as its backend. |
| image.digest | string | `""` | Image digest (when set, overrides tag: registry/repository@digest). |
| image.registry | string | `"ghcr.io"` | Image registry. |
| image.repository | string | `"platform-mesh/platform-mesh/remote-providers-agent-server"` | Image repository (without registry). |
| ingress | object | `{"annotations":{},"className":"","enabled":false,"hosts":[],"tls":[]}` | Optional Ingress exposing the server, for clusters without Gateway API. TLS ends at the Ingress: set tls.enabled=false so the Pod serves plain HTTP, or use your ingress controller's backend TLS annotations to keep TLS to the Pod. |
| pathPrefix | string | `""` | Optional URL path prefix under which /versions and /vN/connections are mounted. It must start with /. Leave empty for root. Use when fronting the server with an ingress that preserves a prefix on the request path (e.g. "/platform-mesh" to serve at https://host/platform-mesh/{versions,v1/connections/...}). |
| port | int | `8443` | Port the server listens on inside the Pod. Exposed through the Service below. |
| security.mountServiceAccountToken | bool | `true` |  |
| service.nodePort | string | `""` | Static NodePort to pin when service.type is NodePort. Leave unset to let Kubernetes assign one from the service-node-port-range. |
| service.type | string | `"ClusterIP"` | Service type exposing the server to Platform Mesh. ClusterIP works for in-cluster deployments; LoadBalancer / NodePort for cross-cluster reachability. |
| tls.enabled | bool | `true` | Serve TLS at the Pod. Set to false when TLS termination happens upstream (ingress / gateway) and the Pod should listen on plain HTTP. When false, no Certificate is issued and no cert volume is mounted. |
| tls.extraDnsNames | list | `[]` | DNS names the TLS cert covers besides the Service's own names (<name>, <name>.<namespace>, <name>.<namespace>.svc and <name>.<namespace>.svc.cluster.local), e.g. an external hostname. |
| tls.ipAddresses | list | `[]` | IP addresses covered by the TLS cert. |
| tls.issuerRef | object | `{"kind":"ClusterIssuer","name":""}` | cert-manager issuer of the Certificate. Leave name empty to skip Certificate creation (user mounts an externally managed Secret under the configured secretName). kind is ClusterIssuer, or Issuer for one in the release namespace. |
| tls.secretName | string | `"remote-providers-agent-server-tls"` | Name of the cert-manager Certificate / resulting Secret holding the server's TLS cert and key. Created by the chart below. |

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
