# kubernetes-graphql-gateway

Basic helm chart that contains listener and gateway

# Local setup

You can install helm chart locally, but you must provide kubeconfig:
```
kubeConfig:
  createSecret: true # the content below must be stored in the secret, set to true to create it
  enabled: true
  content: |-
    apiVersion: v1
```
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| clusterScopedName.prefix | string | `""` | Prefix for the names of cluster-scoped resources (ClusterRoles, ClusterRoleBindings, webhook configurations), so several installations can share a cluster. A global.clusterScopedName value takes precedence over this one |
| clusterScopedName.suffix | string | `""` | Suffix for the names of cluster-scoped resources |
| crds.enabled | bool | `true` |  |
| deployment | object | `{"maxSurge":5,"maxUnavailable":0,"replicas":1,"revisionHistoryLimit":3}` | Default deployment settings applied to both the gateway and listener Deployments. Each setting can be overridden per-deployment via `gateway.deployment.<field>` or `listener.deployment.<field>` (see those blocks in this file). When a per-deployment override is unset, the value from this block is used. |
| exposure.baseDomain | string | `""` | Public hostname without protocol or port; empty preserves standalone behavior. The operator supplies this from PlatformMesh.spec.exposure.baseDomain. |
| exposure.listenerSet.name | string | `"platform-mesh"` | Name of the ListenerSet the routes attach to; the infra chart creates it. |
| exposure.listenerSet.namespace | string | `""` | Namespace of that ListenerSet; empty means the namespace of the route. |
| extraVolumeMounts | list | `[]` |  |
| extraVolumes | list | `[]` |  |
| gateway.deployment | object | `{}` | Per-deployment overrides for the gateway Deployment. Any field set here takes precedence over the matching field in the top-level `deployment` block. Unset fields fall back to the top-level defaults. Example:   gateway:     deployment:       replicas: 3 |
| gateway.extraArgs | list | `[]` |  |
| gateway.grpcMaxRecvMsgSize | int | `4194304` |  |
| gateway.healthCheck.enabled | bool | `true` |  |
| gateway.healthCheck.port | int | `8080` |  |
| gateway.metricsPort | int | `8081` |  |
| gateway.playground | bool | `false` | enable GraphQL playground UI (dev-only; exposes introspection) |
| gateway.port | int | `8080` |  |
| gateway.resources.limits.memory | string | `"1200Mi"` |  |
| gateway.resources.requests.cpu | string | `"250m"` |  |
| gateway.resources.requests.memory | string | `"1000Mi"` |  |
| gatewayApi.httpRoute | object | `{"enabled":true,"filters":[{"type":"URLRewrite","urlRewrite":{"path":{"replacePrefixMatch":"/api/clusters/","type":"ReplacePrefixMatch"}}}],"hostnames":[],"parentRefs":[],"pathPrefix":"/gateway/api/clusters/"}` | configuration for the HTTPRoute resource |
| gatewayApi.httpRoute.filters | list | `[{"type":"URLRewrite","urlRewrite":{"path":{"replacePrefixMatch":"/api/clusters/","type":"ReplacePrefixMatch"}}}]` | list of HTTPRoute filters (default: URLRewrite only, no CORS) |
| gatewayApi.httpRoute.hostnames | list | `[]` | hostnames for the HTTPRoute. Empty derives the base domain and wildcard, or matches all hostnames without a contract. |
| gatewayApi.httpRoute.parentRefs | list | `[]` | Explicit parentRefs of the HTTPRoute; empty attaches it to the ListenerSet named by exposure.listenerSet. |
| health.liveness.failureThreshold | int | `1` |  |
| health.liveness.path | string | `"/healthz"` |  |
| health.liveness.periodSeconds | int | `10` |  |
| health.periodSeconds | int | `10` |  |
| health.readiness.initialDelaySeconds | int | `5` |  |
| health.readiness.path | string | `"/readyz"` |  |
| health.readiness.periodSeconds | int | `10` |  |
| health.startup.failureThreshold | int | `30` |  |
| health.startup.path | string | `"/readyz"` |  |
| health.startup.periodSeconds | int | `10` |  |
| hostAliases.enabled | bool | `false` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.pullPolicy | string | `"IfNotPresent"` |  |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/kubernetes-graphql-gateway"` | The image repository path (without registry) |
| kcp.enabled | bool | `true` | Controls kcp-specific RBAC. Set to true when provider is "kcp" or "multi". |
| kubeConfig.createSecret | bool | `false` |  |
| kubeConfig.enabled | bool | `true` | Mounts an external kubeconfig (for kcp provider). When provider is "kcp" or "multi", this provides the kcp kubeconfig. |
| kubeConfig.path | string | `"/app/kubeconfig/kubeconfig"` |  |
| kubeConfig.secretName | string | `"kcp-root-kubeconfig"` |  |
| listener.additionalPathAnnotationKey | string | `"kcp.io/path"` |  |
| listener.anchorResourceExpression | string | `"true"` | CEL expression that selects which resources trigger a reconcile |
| listener.apiExportEndpointSliceName | string | `"core.platform-mesh.io"` |  |
| listener.cacheNamespaces | list | `[]` | Restrict the cache to these namespaces for namespaced resources (e.g. secrets, configmaps). Cluster-scoped resources are unaffected. When empty, all namespaces are cached. |
| listener.clusterAccessControllerProviders | multi mode only | `"single"` | Comma-separated list of providers for the ClusterAccess controller. Valid values: "kcp", "single". Only valid when provider=multi. Requires enableClusterAccessController=true. |
| listener.deployment | object | `{}` | Per-deployment overrides for the listener Deployment. Any field set here takes precedence over the matching field in the top-level `deployment` block. Unset fields fall back to the top-level defaults. Example:   listener:     deployment:       replicas: 1 |
| listener.enableClusterAccessController | bool | `true` | Enable the ClusterAccess controller. |
| listener.enableResourceController | bool | `true` | Enable the resource controller for watching the configured anchor resource and generating schemas. |
| listener.extraArgs | list | `[]` |  |
| listener.grpcMaxSendMsgSize | int | `4194304` |  |
| listener.grpcPort | int | `50051` |  |
| listener.grpcTLS.certManager.caDuration | string | `"87600h"` | Lifetime of the CA. Certificates signed by a replaced CA are only trusted again once they are renewed, so keep it long. |
| listener.grpcTLS.certManager.caRenewBefore | string | `"720h"` |  |
| listener.grpcTLS.certManager.certDuration | string | `"2160h"` | Lifetime of the listener and gateway certificates; they are reloaded without a restart. |
| listener.grpcTLS.certManager.certRenewBefore | string | `"360h"` |  |
| listener.grpcTLS.certManager.enabled | bool | `true` | Issue the certificates with cert-manager from a CA created by this chart. |
| listener.grpcTLS.enabled | bool | `true` | Mutual TLS for the gRPC schema stream (schemaHandler.type=grpc): the listener requires a client certificate from the gateway and the gateway verifies the listener's server certificate. The stream carries cluster credentials. |
| listener.grpcTLS.existingSecrets.client | string | `""` | kubernetes.io/tls secret (tls.crt, tls.key, ca.crt) with the gateway's client certificate, when certManager.enabled is false. ca.crt must sign the listener's server certificate. |
| listener.grpcTLS.existingSecrets.server | string | `""` | kubernetes.io/tls secret (tls.crt, tls.key, ca.crt) with the listener's server certificate, when certManager.enabled is false. ca.crt must sign the gateway's client certificate. The certificate must be valid for the listener Service name and for localhost. |
| listener.healthCheck.enabled | bool | `false` |  |
| listener.healthCheck.port | int | `3390` |  |
| listener.metricsPort | int | `8091` |  |
| listener.networkPolicy.additionalGrpcFrom | list | `[]` | Additional NetworkPolicy peers (podSelector/namespaceSelector/ipBlock entries) allowed to reach the listener's gRPC port, e.g. an externally deployed gateway. With listener.grpcTLS, such a gateway also needs a client certificate signed by the listener's CA. |
| listener.networkPolicy.enabled | bool | `true` | Create a NetworkPolicy that only allows the gateway pods of this release to reach the listener's gRPC schema port (schemaHandler.type=grpc). The schema stream carries cluster credentials. Other listener ports stay open. Requires a CNI that enforces NetworkPolicy. |
| listener.port | int | `8090` |  |
| listener.provider | string | `"multi"` | Multicluster runtime provider: "single", "kcp", or "multi" (default). "single" watches only the local cluster. "kcp" watches only kcp workspaces. "multi" composes both kcp + single providers. |
| listener.reconcilerGvr | string | `"apibindings.v1alpha2.apis.kcp.io"` | GroupVersionResource for the reconciler to watch |
| listener.resourceControllerProviders | multi mode only | `"kcp"` | Comma-separated list of providers for the resource controller. Valid values: "kcp", "single". Only valid when provider=multi. |
| listener.resources.limits.memory | string | `"600Mi"` |  |
| listener.resources.requests.cpu | string | `"250m"` |  |
| listener.resources.requests.memory | string | `"500Mi"` |  |
| listener.workspaceSchemaKubeconfigOverride | string | `""` |  |
| log.noJson | bool | `false` |  |
| rbac.enabled | bool | `true` |  |
| roles | object | `{"gateway":"shared","listener":"shared"}` | Where each role runs: `shared` in the shared Deployment together with every other shared role, `standalone` in a Deployment of its own, `disabled` not at all. The shared Deployment is sized by `gateway.resources` and scaled by `gateway.deployment`: every replica of it then runs a listener of its own |
| roles.gateway | string | `"shared"` | Serves GraphQL from the schemas of the listener |
| roles.listener | string | `"shared"` | Watches the clusters and generates their GraphQL schemas |
| schemaHandler | object | `{"schemasDir":"/app/schemas","sharedVolume":{"accessMode":"ReadWriteOnce","size":"500Mi","storageClassName":""},"type":"grpc"}` | Schema handler type: "grpc" or "file" |
| schemaHandler.schemasDir | string | `"/app/schemas"` | Directory path for schema files (used when type is "file") |
| schemaHandler.sharedVolume | object | `{"accessMode":"ReadWriteOnce","size":"500Mi","storageClassName":""}` | Shared volume configuration (used when type is "file") |
| singleKubeConfig | object | `{"createInClusterSecret":true,"enabled":true,"path":"/app/single-kubeconfig/kubeconfig","secretName":"single-kubeconfig"}` | Single-provider kubeconfig. Used when listener.provider=multi. |
| singleKubeConfig.createInClusterSecret | bool | `true` | Auto-generate an in-cluster kubeconfig using the pod's service account. Set to false if providing your own secret via secretName. |
| tracing.collector.endpoint | string | `"observability-opentelemetry-collector.platform-mesh-observability.svc.cluster.local:4317"` |  |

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
