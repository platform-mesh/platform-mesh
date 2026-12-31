# marketplace-ui

Helm Chart for the marketplace-ui

## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| deployment.affinity | object | `{}` | Pod affinity of the Deployment pods. |
| deployment.maxSurge | int | `5` |  |
| deployment.maxUnavailable | int | `0` |  |
| deployment.podDisruptionBudget.enabled | bool | `false` | Render a PodDisruptionBudget for the pods. It is rendered only when deployment.replicas is 2 or more. |
| deployment.podDisruptionBudget.maxUnavailable | string | `nil` | Maximum number or percentage of unavailable pods. Set this or minAvailable, not both. |
| deployment.podDisruptionBudget.minAvailable | string | `nil` | Minimum number or percentage of available pods. Set this or maxUnavailable, not both. With neither, minAvailable is 1. |
| deployment.replicas | string | `nil` | Number of pods, for example 2. Unset (null) keeps the Kubernetes default of one pod. |
| deployment.topologySpreadConstraints | list | `[]` | Topology spread constraints of the Deployment pods, for example over zones. |
| exposure.baseDomain | string | `""` | Public hostname without protocol or port. Required for public resources; the platform-mesh operator supplies it from PlatformMesh.spec.exposure. |
| exposure.listenerSet.name | string | `"platform-mesh"` | Name of the ListenerSet the routes attach to; the infra chart creates it. |
| exposure.listenerSet.namespace | string | `""` | Namespace of that ListenerSet; empty means the namespace of the route. |
| gatewayApi.enabled | bool | `true` |  |
| gatewayApi.httpRoute.filters | list | `[]` | list of HTTPRoute filters (default: none) |
| gatewayApi.httpRoute.hostnames | list | `[]` | Explicit route hostnames; empty uses exposure.baseDomain and its wildcard. |
| gatewayApi.httpRoute.parentRefs | list | `[]` | Explicit parentRefs of the HTTPRoute; empty attaches it to the ListenerSet named by exposure.listenerSet. |
| gatewayApi.httpRoute.pathPrefix | string | `"/ui/marketplace"` |  |
| health.port | int | `8080` |  |
| health.readiness.path | string | `"/healthz"` |  |
| health.startup.path | string | `"/healthz"` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.pullPolicy | string | `"IfNotPresent"` |  |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/marketplace-ui"` | The image repository path (without registry) |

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
