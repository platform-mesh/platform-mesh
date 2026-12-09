# authorization-controller

Reconciles Platform Mesh role bindings and API export policies

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Backend configuration

The PlatformMesh operator installs this chart and sets `authorization.backend` to match
`spec.authorization.backend` on the PlatformMesh instance. Tilt sets the same value in
local development. The operator provisions both scoped kubeconfig secrets. The chart uses
`openfga.endpoint` only with the OpenFGA backend.

During an OpenFGA upgrade the operator supplies `migration.inventory` and `migration.owner`
to run the import Job in place of the controller Deployment. The controller starts after
the operator verifies the import.
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| authorization.backend | string | `"openfga"` | Platform Mesh authorization backend. Set to openfga or kube to match the PlatformMesh spec. |
| deployment.resources.limits.cpu | string | `"500m"` |  |
| deployment.resources.limits.memory | string | `"128Mi"` |  |
| deployment.resources.requests.cpu | string | `"40m"` |  |
| deployment.resources.requests.memory | string | `"50Mi"` |  |
| image.digest | string | `""` | Image digest, which takes precedence over the tag. |
| image.registry | string | `"ghcr.io"` | Image registry. |
| image.repository | string | `"platform-mesh/platform-mesh/authorization-controller"` | Image repository path. The default is the Platform Mesh release image. |
| image.tag | string | `""` | Image tag. Defaults to the chart appVersion. |
| kcp.kubeconfig.secret | string | `"authorization-controller-kubeconfig"` | Secret for read-write access to the authorization and system APIExports. |
| kcp.readKubeconfig.secret | string | `"authorization-controller-read-kubeconfig"` | Secret for read-only access to the core and providers APIExports. |
| migration.inventory | string | `""` | ConfigMap with the verified workspace inventory for an OpenFGA upgrade. |
| migration.owner | string | `""` | UID of the PlatformMesh object that owns the import. |
| openfga.endpoint | string | `"openfga.platform-mesh-system.svc.cluster.local:8081"` | OpenFGA gRPC endpoint used with the openfga backend. |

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
