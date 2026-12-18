# account-operator

A Helm chart to deploy platform-mesh Account-Operator

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)

## Requirements

| Repository | Name | Description | Sources |
|------------|------|-------------|---------|
| `oci://ghcr.io/platform-mesh/helm-charts` | `common` | The `common` chart is a library of common resources that are shared across all other charts in the repository. It has no templates, but provides helm template functions and [default values](https://github.com/platform-mesh/helm-charts/blob/main/charts/common/values.yaml) that can be used by other charts. |[source](https://github.com/platform-mesh/helm-charts/tree/main/charts/common)|
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| clusterScopedName.prefix | string | `""` | Prefix for the names of cluster-scoped resources (ClusterRoles, ClusterRoleBindings, webhook configurations), so several installations can share a cluster. A global.clusterScopedName value takes precedence over this one |
| clusterScopedName.suffix | string | `""` | Suffix for the names of cluster-scoped resources |
| componentsReady.authorization.enabled | bool | `true` | Wait for the pm-openfga-operator (condition AuthorizationReady) before an Account is Ready. Switch off where the pm-openfga-operator is not deployed: nothing would set the condition, and no Account would become Ready |
| componentsReady.identity.enabled | bool | `true` | Wait for the pm-keycloak-operator (condition IdentityReady) before an organization is Ready. Switch off where the pm-keycloak-operator is not deployed: nothing would set the condition, and no organization would become Ready |
| controllers.accountInfo.enabled | bool | `true` | Enable AccountInfo controller |
| deployment.affinity | object | `{}` | Pod affinity of the Deployment pods. |
| deployment.podDisruptionBudget.enabled | bool | `false` | Render a PodDisruptionBudget for the pods. It is rendered only when deployment.replicas is 2 or more. |
| deployment.podDisruptionBudget.maxUnavailable | string | `nil` | Maximum number or percentage of unavailable pods. Set this or minAvailable, not both. |
| deployment.podDisruptionBudget.minAvailable | string | `nil` | Minimum number or percentage of available pods. Set this or maxUnavailable, not both. With neither, minAvailable is 1. |
| deployment.replicas | int | `1` |  |
| deployment.revisionHistoryLimit | int | `3` |  |
| deployment.specTemplate.annotations | object | `{}` | The annotations for the deployment |
| deployment.specTemplate.labels | object | `{}` | The labels for the deployment |
| deployment.topologySpreadConstraints | list | `[]` | Topology spread constraints of the Deployment pods, for example over zones. |
| hostAliases.enabled | bool | `false` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/account-operator"` | The image repository path (without registry) |
| init.enabled | bool | `false` | Install what the component owns in kcp (its APIExports, schemas, bindings and webhooks in root:platform-mesh-system) in an init container running the image's `init` command, with the component's own kcp kubeconfig. Needs the platform-mesh-operator to run with `componentsInit`, which then leaves these objects to the component and makes that kubeconfig admin of the component's workspace only |
| istio.enabled | bool | `false` |  |
| kcp | object | `{"apiExportEndpointSliceName":"core.platform-mesh.io"}` | The kcp configuration |
| kcp.apiExportEndpointSliceName | string | `"core.platform-mesh.io"` | kcp APIExportEndpointSliceName which is used for reconciliation |
| kubeconfigSecret | string | `"account-operator-kubeconfig"` | Name of the Secret holding the kubeconfig used to reach the API server. This Secret is not created by this Helm chart and is not meant to be created by the user: in a regular Platform Mesh installation it is created and managed by the PM Operator, which provisions a `<component>-kubeconfig` Secret for each PM component. |
| log.level | string | `"info"` | Log level |
| log.noJson | bool | `true` | Disable JSON log formatting |
| metrics.port | int | `9090` |  |
| oidc | object | `{"caFileRef":{"key":"tls.crt","name":"domain-certificate-ca"},"clientSecretRefs":{},"clients":{},"issuerUrl":"","scopes":[]}` | An OIDC issuer that is the same for every account: an external issuer, used instead of Keycloak. The operator publishes it in every AccountInfo, where the portal reads it for the kubeconfigs it hands out. Leave the issuer empty with Keycloak, whose operator publishes the realm of each organization |
| oidc.caFileRef | object | `{"key":"tls.crt","name":"domain-certificate-ca"}` | Secret with the CA of the issuer, published for clients to verify the issuer with. The default is the CA of the domain certificate, as for kcp. Set the name to "" for an issuer whose certificate is publicly trusted |
| oidc.clientSecretRefs | object | `{}` | Secrets of the clients that are not public: client name to the `name` and `key` of a Secret in the release namespace that holds the client secret. The operator publishes them in every AccountInfo and the portal puts the one of `kubectl` into the kubeconfigs it hands out, so they protect nothing: only for an issuer whose clients cannot be public. Read at startup: restart the operator after changing a Secret |
| oidc.clients | object | `{}` | Clients of the issuer, client name to client ID. The portal looks the client of kubeconfigs up as `kubectl` |
| oidc.issuerUrl | string | `""` | The issuer URL, as it appears in the iss claim |
| oidc.scopes | list | `[]` | Scopes clients request besides openid, e.g. email and groups |
| operator.leaderElect | bool | `true` |  |
| security.mountServiceAccountToken | bool | `true` | Mount the service account token |
| subroutines.accountInfo.enabled | bool | `true` | Enable AccountInfo subroutine |
| subroutines.workspace.enabled | bool | `true` | Enable workspace subroutine |
| subroutines.workspaceReady.enabled | bool | `true` | Enable workspace ready subroutine |
| subroutines.workspaceType.enabled | bool | `true` | Enable workspace type subroutine |
| tracing.collector.endpoint | string | `"observability-opentelemetry-collector.observability.svc.cluster.local:4317"` | OpenTelemetry collector endpoint |
| tracing.enabled | bool | `false` | Toggle to enable/disable OpenTelemetry tracing |
| webhooks.additionalAccountTypes[0] | string | `"account"` |  |
| webhooks.caDuration | string | `"2160h"` | CA certificate duration (default: 3 months) |
| webhooks.caRenewBefore | string | `"720h"` | CA certificate renewal time before expiration (default: 30 days) |
| webhooks.certDir | string | `"/certs"` | The directory for webhook certificates |
| webhooks.certDuration | string | `"2160h"` | Serving certificate duration (default: 3 months) |
| webhooks.certRenewBefore | string | `"720h"` | Serving certificate renewal time before expiration (default: 30 days) |
| webhooks.denyList | list | `["admin","root","system","www"]` | List of denied organization names |
| webhooks.enabled | bool | `true` | Enable webhooks |
| webhooks.register | bool | `false` | Register webhooks, flag to toggle if webhooks should be registered on the runtime cluster |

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
