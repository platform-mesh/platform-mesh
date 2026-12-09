# pm-openfga-operator

Manages OpenFGA authorization of a Platform Mesh installation (openfga.platform-mesh.io)

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Authorization rollout

The PlatformMesh operator sets `authorizationMigration.pauseWriters` while
replacing legacy authorization writers. For a standalone deployment, set it
to `false` after the matching authorization controller and its permissions
are ready.

## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| authorizationMigration.pauseWriters | bool | `true` | Keep the controllers paused during the installation’s authorization handoff. |
| caSecret | string | `"domain-certificate"` | Name of the secret containing the CA certificate for outbound TLS trust (key: tls.crt or ca.crt) |
| clusterScopedName.prefix | string | `""` | Prefix for the names of cluster-scoped resources (ClusterRoles, ClusterRoleBindings), so several installations can share a cluster. A global.clusterScopedName value takes precedence over this one |
| clusterScopedName.suffix | string | `""` | Suffix for the names of cluster-scoped resources |
| coreModule | string | `""` | OpenFGA authorization model every organization's store starts from. Empty uses the model built into the operator (apis/static-assets/components/pm-openfga-operator/coremodule.fga), so changing it takes a new image. Operator images older than this chart need it set, they cannot start without a model file |
| deployment.resources.limits.cpu | string | `"260m"` |  |
| deployment.resources.limits.memory | string | `"512Mi"` |  |
| deployment.resources.requests.cpu | string | `"150m"` |  |
| deployment.resources.requests.memory | string | `"128Mi"` |  |
| deployment.revisionHistoryLimit | int | `3` | Number of old ReplicaSets to retain for rollback |
| enableHttp2 | bool | `true` |  |
| environment | string | `""` | environment indicator, used for logging and observability |
| featureGates | object | `{}` |  |
| generator.extraArgs | list | `[]` | Extra arguments passed to the generator binary |
| health.port | int | `8090` |  |
| hostAliases.enabled | bool | `false` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/pm-openfga-operator"` | The image repository path (without registry) |
| init.enabled | bool | `false` | Install what the component owns in kcp (its APIExports, schemas, bindings and webhooks in root:platform-mesh-system) in an init container running the image's `init` command, with the component's own kcp kubeconfig. Needs the platform-mesh-operator to run with `componentsInit`, which then leaves these objects to the component and makes that kubeconfig admin of the component's workspace only |
| initializer.extraArgs | list | `[]` |  |
| initializer.kubeconfigSecret | string | `"openfga-initializer-kubeconfig"` | The kubeconfig secret for the initializer role, mounted into whichever Deployment runs it. Empty uses kubeconfigSecret, whose credentials must then reach the workspace of the WorkspaceType |
| initializer.subroutines.workspaceEnabled | bool | `true` | Enable WorkspaceInitializer subroutine (FGA Store + AccountInfo setup) |
| kubeconfigSecret | string | `"pm-openfga-operator-kubeconfig"` | The kubeconfig secret of the roles that have none of their own |
| log.level | string | `"info"` | Log level |
| log.noJson | bool | `true` | Disable JSON log formatting |
| metrics.port | int | `9090` |  |
| openfga.endpoint | string | `"openfga.platform-mesh-system.svc.cluster.local:8081"` | OpenFGA gRPC endpoint (host:port) |
| openfga.storeIDCacheTTL | string | `""` | TTL for the OpenFGA store ID cache (e.g. 5m, 1h). Empty uses app default (5m). |
| operator.extraArgs | list | `[]` |  |
| operator.leaderElect | bool | `true` |  |
| operator.maxConcurrentReconciles | int | `10` |  |
| operator.shutdownTimeout | string | `"1m"` |  |
| region | string | `""` | region indicator, used for logging and observability |
| roles | object | `{"controller":"shared","generator":"shared","initializer":"shared","system":"shared","terminator":"shared"}` | Where each role of the operator runs: `shared` in the shared Deployment together with every other shared role, `standalone` in a Deployment of its own, `disabled` not at all |
| roles.controller | string | `"shared"` | Writes Stores, AuthorizationModels and account tuples to OpenFGA |
| roles.generator | string | `"shared"` | Generates AuthorizationModels from the APIBindings of an organization |
| roles.initializer | string | `"shared"` | Initializes organization and account workspaces |
| roles.system | string | `"shared"` | Writes the bind tuples of APIExportPolicies to OpenFGA |
| roles.terminator | string | `"shared"` | Cleans up after organization and account workspaces in deletion |
| system.extraArgs | list | `[]` | Extra arguments passed to the system binary |
| system.kubeconfigSecret | string | `""` | The kubeconfig secret for the system role, mounted into whichever Deployment runs it. Empty uses kubeconfigSecret |
| terminator.extraArgs | list | `[]` |  |
| terminator.kubeconfigSecret | string | `"openfga-terminator-kubeconfig"` | The kubeconfig secret for the terminator role, mounted into whichever Deployment runs it. Empty uses kubeconfigSecret, whose credentials must then reach the workspace of the WorkspaceType |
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
