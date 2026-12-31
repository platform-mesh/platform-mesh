# portal

Helm Chart for the Platform Mesh Portal

## Requirements

| Repository | Name | Description | Sources |
|------------|------|-------------|---------|
| `file://../common` | `common` | The `common` chart is a library of common resources that are shared across all other charts in the repository. It has no templates, but provides helm template functions and [default values](https://github.com/openmfp/helm-charts/blob/main/charts/common/values.yaml) that can be used by other charts. |[source](https://github.com/openmfp/helm-charts/tree/main/charts/common)|
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| auth.default.clientId | string | `"welcome"` | client id |
| auth.default.discoveryUrl | string | `""` | Explicit discovery URL; empty derives the public Keycloak realm discovery URL. |
| caSecret | string | `"domain-certificate"` | Name of the Secret containing the domain TLS CA certificate (key: ca.crt). Trusted independently when set alone. When webhookCaSecret is also set, a combine-ca init container merges both CAs into /etc/ssl/certs/ca-bundle.crt. |
| deployment.affinity | object | `{}` | Pod affinity of the Deployment pods. |
| deployment.podDisruptionBudget.enabled | bool | `false` | Render a PodDisruptionBudget for the pods. It is rendered only when deployment.replicas is 2 or more. |
| deployment.podDisruptionBudget.maxUnavailable | string | `nil` | Maximum number or percentage of unavailable pods. Set this or minAvailable, not both. |
| deployment.podDisruptionBudget.minAvailable | string | `nil` | Minimum number or percentage of available pods. Set this or maxUnavailable, not both. With neither, minAvailable is 1. |
| deployment.replicas | string | `nil` | Number of pods, for example 2. Unset (null) keeps the Kubernetes default of one pod. |
| deployment.topologySpreadConstraints | list | `[]` | Topology spread constraints of the Deployment pods, for example over zones. |
| developmentLandcsape | string | `"false"` | development landscape toggle. Set to "true" only in local/dev environments to enable dev-only UI features. Permissible values: "true", "false" |
| environment | string | `""` | environment label propagated to observability (e.g. logs, traces). Permissible values: any string (e.g. production, staging, development) |
| exposure.baseDomain | string | `""` | Public hostname without protocol or port. Required for public resources; the platform-mesh operator supplies it from PlatformMesh.spec.exposure. |
| exposure.listenerSet.name | string | `"platform-mesh"` | Name of the ListenerSet the routes attach to; the infra chart creates it. |
| exposure.listenerSet.namespace | string | `""` | Namespace of that ListenerSet; empty means the namespace of the route. |
| exposure.normalizedPort | string | `""` | URL port string derived by the platform-mesh operator from protocol and port: empty for HTTP/80 or HTTPS/443, otherwise ":<port>". |
| exposure.port | int | `443` | Public port. |
| exposure.protocol | string | `"https"` | Public URL protocol. Operator-owned in Platform Mesh. |
| featureToggles | string | `"enableSessionAutoRefresh=true"` |  |
| gatewayApi.enabled | bool | `true` | toggle to enable the Gateway API |
| gatewayApi.httpRoute.filters | list | `[]` | list of HTTPRoute filters (default: none) |
| gatewayApi.httpRoute.hostnames | list | `[]` | hostnames for the HTTPRoute. Empty uses exposure.baseDomain and its wildcard. |
| gatewayApi.httpRoute.parentRefs | list | `[]` | Explicit parentRefs of the HTTPRoute; empty attaches it to the ListenerSet named by exposure.listenerSet. |
| gatewayApi.httpRoute.pathPrefix | string | `"/"` |  |
| health.port | int | `8080` | health port to be used by probes |
| hostAliases | object | `{"enabled":false,"entries":[]}` | hostAliases configuration |
| hostAliases.enabled | bool | `false` | enable hostAliases |
| hostAliases.entries | list | `[]` | hostAliases entries |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.pullPolicyOverride | string | `"IfNotPresent"` |  |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/portal"` | The image repository path (without registry) |
| initContainers | list | `[]` | additional init containers to run before the main container (appended after combine-ca when enabled) |
| kcp.kubeconfigSecret | string | `"portal-kubeconfig"` |  |
| kcp.url | string | `""` | kcp API URL (e.g. https://localhost:8443 for local setup) |
| kubeconfigSecret | string | `""` | allows the configuration of a kubeconfig secret for external api servers |
| port | int | `8080` |  |
| uiOptions | string | `"enableFeatureToggleSetting"` |  |
| validWebcomponentUrls | string | `".?"` |  |
| validation.path | string | `"/validate"` | Path of the extension-manager validation webhook |
| validation.port | int | `8088` | Port of the extension-manager validation webhook |
| validation.protocol | string | `"http"` | Protocol used to reach the extension-manager validation webhook. Permissible values: http, https |
| validation.service | string | `"extension-manager-operator-server"` | Service name of the extension-manager validation webhook |
| webhookCaSecret | string | `"pm-openfga-authz-webhook-cert"` | Name of the Secret containing the pm-openfga-authz-webhook CA certificate (key: ca.crt). Trusted independently when set alone, or combined with caSecret when both are set. Setting both CA secrets to empty disables NODE_EXTRA_CA_CERTS. |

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
