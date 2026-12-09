# extension-manager-virtual-workspace

A Helm chart to deploy the Platform Mesh contentconfigurations virtual workspace, which serves the ContentConfigurations that apply to a workspace behind the kcp front-proxy at /services/contentconfigurations

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)

## Requirements

| Repository | Name | Description | Sources |
|------------|------|-------------|---------|
| `file://../common` | `common` | The `common` chart is a library of common resources that are shared across all other charts in the repository. It has no templates, but provides helm template functions and [default values](https://github.com/platform-mesh/platform-mesh/blob/main/charts/common/values.yaml) that can be used by other charts. |[source](https://github.com/platform-mesh/platform-mesh/tree/main/charts/common)|
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| authenticationKubeconfigSecretName | string | `"portal-kubeconfig"` |  |
| cert.duration | string | `"2160h0m0s"` | Certificate duration |
| cert.extraDnsNames | list | `["localhost"]` | Extra DNS names for the certificate |
| cert.issuer.kind | string | `"Issuer"` | Issuer reference |
| cert.issuer.name | string | `"root-server-ca"` | Issuer name |
| cert.key.algorithm | string | `"RSA"` | Key algorithm (e.g. RSA or ECDSA) |
| cert.key.size | int | `4096` | Key size (e.g. 2048, 3072, 4096 for RSA or 256, 384, 521 for ECDSA) |
| cert.renewBefore | string | `"168h0m0s"` | Certificate renew before |
| cert.secretName | string | `"extension-manager-virtual-workspace-cert"` | Secret name to store the certificate |
| clientCASecretName | string | `"frontproxy-merged-client-ca"` |  |
| deployment.accountEntityName | string | `"core_platform-mesh_io_account"` |  |
| deployment.contentForLabel | string | `"ui.platform-mesh.io/content-for"` |  |
| deployment.entityLabel | string | `"ui.platform-mesh.io/entity"` |  |
| deployment.mainEntityName | string | `"main"` |  |
| deployment.resourceSchemaName | string | `""` | Name of the APIResourceSchema of ContentConfigurations. Empty uses the one the extension-manager-operator of this release installs; images older than this chart need it set |
| deployment.resourceSchemaWorkspace | string | `""` | Workspace of that APIResourceSchema. Empty uses root:platform-mesh-system (older images default to root:openmfp-system) |
| deployment.revisionHistoryLimit | int | `3` |  |
| hostAliases.enabled | bool | `false` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/extension-manager-virtual-workspace"` | The image repository path (without registry) |
| kcp.internalFrontProxyUrl | string | `""` | Required kcp front-proxy root URL supplied by the operator; used for cluster-aware clients. |
| kubeconfigSecretName | string | `"account-operator-kubeconfig"` |  |
| requestHeaderClientCASecretName | string | `"root-requestheader-client-ca"` |  |
| service.port | int | `8443` |  |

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
