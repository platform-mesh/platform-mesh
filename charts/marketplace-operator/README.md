# marketplace-operator

Writes the RBAC for the marketplace Policies into provider workspaces (marketplace.platform-mesh.io)

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| hostAliases | object | `{"enabled":false,"entries":[]}` | Static host entries for the pods, e.g. to reach kcp's virtual workspace URLs (the shard hostnames) where DNS does not resolve them |
| image.digest | string | `""` | When set, the image is pulled by digest instead of by tag |
| image.registry | string | `"ghcr.io"` |  |
| image.repository | string | `"platform-mesh/platform-mesh/marketplace-operator"` |  |
| kubeconfigSecret | string | `"marketplace-controller-kubeconfig"` | Secret with the kubeconfig (key: kubeconfig) for the workspace that holds the marketplace APIExports, mounted at /kubeconfig. platform-mesh-operator creates it |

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
