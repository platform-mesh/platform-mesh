# pm-authentication-operator

Configures kcp to authenticate the users of the organizations of a Platform Mesh installation, whatever identity provider issues their tokens

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| clusterScopedName.prefix | string | `""` | Prefix for the names of cluster-scoped resources (ClusterRoles, ClusterRoleBindings), so several installations can share a cluster. A global.clusterScopedName value takes precedence over this one |
| clusterScopedName.suffix | string | `""` | Suffix for the names of cluster-scoped resources |
| deployment.resources.limits.cpu | string | `"260m"` |  |
| deployment.resources.limits.memory | string | `"512Mi"` |  |
| deployment.resources.requests.cpu | string | `"150m"` |  |
| deployment.resources.requests.memory | string | `"128Mi"` |  |
| deployment.revisionHistoryLimit | int | `3` | Number of old ReplicaSets to retain for rollback |
| environment | string | `""` | environment indicator, used for logging and observability |
| hostAliases.enabled | bool | `false` |  |
| idp.allowUnverifiedEmails | Development only | `false` | Accept tokens whose email is not verified. Must be false in production. |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/pm-authentication-operator"` | The image repository path (without registry) |
| initializer.extraArgs | list | `[]` | Extra arguments passed to the initializer |
| jwt.additionalAudiences | list | `[]` | Audiences to trust in addition to the clients of an organization |
| jwt.groupClaim | string | `"groups"` | Token claim kcp takes the groups from |
| jwt.groupPrefix | string | `""` | Prefix kcp puts in front of every group |
| jwt.userIdClaim | string | `"email"` | Token claim kcp takes the username from |
| jwt.userPrefix | string | `""` | Prefix kcp puts in front of the username |
| kubeconfigSecret | string | `"pm-authentication-operator-kubeconfig"` | The kcp kubeconfig secret of the controller, the initializer and the terminator. It points at root:platform-mesh-system (the core.platform-mesh.io APIExportEndpointSlice); its credentials must also reach root and root:orgs |
| log.level | string | `"info"` | Log level |
| log.noJson | bool | `true` | Disable JSON log formatting |
| operator.extraArgs | list | `[]` | Extra arguments passed to the controller |
| orgGroupPrefix | string | `""` | Prefix of the group whose members belong to an organization, see `requireOrgGroup` |
| region | string | `""` | region indicator, used for logging and observability |
| requireOrgGroup | bool | `false` | Only accept tokens whose groups contain the organization's group (`orgGroupPrefix` followed by the organization's name). For an issuer shared by all organizations, which alone does not tell them apart |
| terminator.extraArgs | list | `[]` | Extra arguments passed to the terminator |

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
