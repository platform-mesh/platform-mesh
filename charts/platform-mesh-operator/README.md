# platform-mesh-operator

A Helm chart to automate bootstrapping of new environment

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Service configuration

Quickstart and Tilt apply the bundled [kind overlay](files/kind-values.yaml) automatically.
For a manual kind installation or upgrade, pass `--values charts/platform-mesh-operator/files/kind-values.yaml` before your own values file.

Set `services.<service-name>.enabled` to `true` to enable a service or `false` to disable it.
Put its chart settings under `services.<service-name>.values` in your values file, for example `my-values.yaml`:

```yaml
services:
  openfga:
    enabled: true
    values:
      replicaCount: 2
```

Apply the file with:

```shell
helm upgrade platform-mesh-operator ./charts/platform-mesh-operator \
  --namespace platform-mesh-system --reset-then-reuse-values \
  --values my-values.yaml
```

This preserves existing overrides while applying the new chart defaults.

## Profile lifecycle

With `ocm.enabled=true`, Helm creates `platform-mesh-profile` once during install,
if the ConfigMap does not already exist. Upgrades do not create or update it, even
when `ocm.profile`, gateway values, or the bundled profile contents change. Maintain
the deployment metadata explicitly in your own configuration or GitOps source after
installation. Service values in an existing profile are ignored; move customized
`components.services.<service>.values` into `services.<service>.values` Helm overrides before
upgrading the chart and operator together.

The profile has `helm.sh/resource-policy: keep`, so it survives Helm upgrades and
uninstall. Remove it explicitly when decommissioning the installation. Keep
`ocm.enabled=true` on upgrades if this release manages the OCM and PlatformMesh
resources; the install-only behavior applies specifically to the profile.

Before upgrading a release that already manages the profile without this
annotation, preserve it once:

```shell
kubectl annotate configmap platform-mesh-profile -n platform-mesh-system \
  helm.sh/resource-policy=keep --overwrite
```

The chart blocks an upgrade of an unprotected profile owned by the same release.
This check uses Helm's live cluster lookup; use `--dry-run=server` when previewing
an upgrade. Offline `helm template` cannot inspect existing resources. Tools that
repeatedly apply install-mode renders must manage the profile separately.
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| certificateSecretName | string | `"domain-certificate"` | TLS Secret containing tls.crt, tls.key, and ca.crt. Its ca.crt is trusted by the operator. |
| certificates | object | `{"selfSigned":{"caSecretName":"domain-certificate-ca","enabled":false}}` | Certificate issuance configuration. Requires cert-manager when selfSigned.enabled=true. |
| certificates.selfSigned | object | `{"caSecretName":"domain-certificate-ca","enabled":false}` | Create a private self-signed CA and use it to issue the gateway certificate. Keep disabled when the TLS Secret is managed externally. |
| certificates.selfSigned.caSecretName | string | `"domain-certificate-ca"` | Secret containing the generated private CA certificate and key. |
| clusterScopedName.prefix | string | `""` | Prefix for the names of cluster-scoped resources (ClusterRoles, ClusterRoleBindings, webhook configurations), so several installations can share a cluster. A global.clusterScopedName value takes precedence over this one |
| clusterScopedName.suffix | string | `""` | Suffix for the names of cluster-scoped resources |
| componentsInit | bool | `false` | Let the components install their own objects into kcp, in an init container. The operator then creates the workspaces and applies the wiring only, and writes each component's kubeconfig Secret for a ServiceAccount `<component>-operator` that is admin of root:platform-mesh-system and of nothing else; it stays the only holder of kcp admin. Set `services.<component>.values.init.enabled: true` alongside this option. |
| crds.enabled | bool | `true` |  |
| deployment.affinity | object | `{}` | Pod affinity of the Deployment pods. |
| deployment.podDisruptionBudget.enabled | bool | `false` | Render a PodDisruptionBudget for the pods. It is rendered only when deployment.replicas is 2 or more. |
| deployment.podDisruptionBudget.maxUnavailable | string | `nil` | Maximum number or percentage of unavailable pods. Set this or minAvailable, not both. |
| deployment.podDisruptionBudget.minAvailable | string | `nil` | Minimum number or percentage of available pods. Set this or maxUnavailable, not both. With neither, minAvailable is 1. |
| deployment.replicas | int | `1` |  |
| deployment.topologySpreadConstraints | list | `[]` | Topology spread constraints of the Deployment pods, for example over zones. |
| extraArgs[0] | string | `"--subroutines-feature-toggles-enabled=true"` |  |
| gateway | object | `{"baseDomain":"","className":"","clusterIP":"","port":8443}` | Gateway/exposure configuration (used when ocm.enabled=true). |
| gateway.baseDomain | string | `""` | Public DNS name used for Platform Mesh endpoints. |
| gateway.className | string | `""` | Name of the GatewayClass the Platform Mesh Gateway attaches to. Set this to the GatewayClass registered by your own controller (e.g. `envoy`, `istio`) to run Platform Mesh on a different Gateway API implementation. |
| gateway.clusterIP | string | `""` | ClusterIP of the gateway controller Service. Required with the kind profile for service host aliases; production uses public DNS. |
| gateway.port | int | `8443` | External HTTPS port exposed by the Gateway. |
| idp.registrationAllowed | bool | `false` |  |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/platform-mesh-operator"` | The image repository path (without registry) |
| infra.deploymentTechnology | string | `"fluxcd"` | Deployment technology used for infrastructure and components: fluxcd or argocd. |
| istio.enabled | bool | `false` |  |
| jwt.userIdClaim | string | `"email"` |  |
| kcp | object | `{"frontProxyPort":null}` | kcp connectivity configuration (used when ocm.enabled=true). |
| kcp.frontProxyPort | string | `nil` | Internal kcp front-proxy Service port; empty uses gateway.port, matching the derived FrontProxy external port. |
| log.level | string | `"info"` | log level. Permissible values: debug, info, warn, error |
| ocm | object | `{"bundledTrustedRoot":true,"component":{"name":"platform-mesh"},"enabled":false,"installSigningCertificate":true,"profile":"production","repo":{"name":"platform-mesh"},"repository":"ghcr.io/platform-mesh","signatureName":"platform-mesh","signingIdentity":"","signingIssuer":"https://token.actions.githubusercontent.com","version":"0.5.2"}` | When enabled, manages the OCM Repository/Component CRs and the PlatformMesh CR, and creates the profile ConfigMap once on Helm install if absent. Helm upgrades preserve the existing deployment metadata profile. Service values Secrets are managed on every render, including operator-only installations. Disable to supply PlatformMesh resources from a separate GitOps source. |
| ocm.bundledTrustedRoot | bool | `true` | Verify keyless signatures with the Sigstore trusted root bundled in the chart, without access to Sigstore. Set to false to have the OCM controller fetch the current trusted root instead. |
| ocm.component.name | string | `"platform-mesh"` | Name of the OCM Component resource referenced by PlatformMesh.spec.ocm. |
| ocm.enabled | bool | `false` | Enable the bundled installation resources. Keep enabled on upgrades to continue managing the OCM and PlatformMesh resources. |
| ocm.installSigningCertificate | bool | `true` | Set to false when the OCM component is signed by a different trusted key, the Secret ocm-signing-public-cert must then exist with a .ocmconfig key verifying ocm.signatureName. |
| ocm.profile | string | `"production"` | Initial profile, applied only on Helm install when no profile ConfigMap exists. Changes on upgrade do not update the profile. Profiles contain deployment metadata only. For kind service settings, also pass the bundled `files/kind-values.yaml` overlay. |
| ocm.repo.name | string | `"platform-mesh"` | Name of the OCM Repository resource referenced by PlatformMesh.spec.ocm. |
| ocm.repository | string | `"ghcr.io/platform-mesh"` | OCI registry (and optional path) the Platform Mesh OCM components are read from. Point this at a mirror, or at a fork's registry, to install from there. |
| ocm.signatureName | string | `"platform-mesh"` | Name of the OCM signature the components are verified against. `platform-mesh` is the keyless signature of a release. Releases signed with a key need their name: `v26.11.platform-mesh.platform-mesh`, or `platform-mesh.platform-mesh` for Platform Mesh 26.10.x and older. |
| ocm.signingIdentity | string | `""` | Identity that must have made a keyless signature. Empty derives the release workflow at the tag of `ocm.version`; set it for prereleases, forks and mirrors. |
| ocm.signingIssuer | string | `"https://token.actions.githubusercontent.com"` | OIDC issuer of `ocm.signingIdentity`. |
| ocm.version | string | `"0.5.2"` | Platform Mesh OCM component version to reconcile. |
| operator.leaderElect | bool | `true` |  |
| platformMesh | object | `{"authentication":{},"extraFeatureToggles":[],"values":{}}` | Additions to the PlatformMesh resource (used when ocm.enabled=true). |
| platformMesh.authentication | object | `{}` | `spec.authentication` of the PlatformMesh resource: the OIDC issuer kcp and the portal use instead of Keycloak. Needs the `feature-disable-keycloak` toggle. |
| platformMesh.extraFeatureToggles | list | `[]` | Feature toggles to set on the PlatformMesh resource, next to the ones the chart sets, e.g. `feature-disable-keycloak`. |
| platformMesh.values | object | `{}` | `spec.values` of the PlatformMesh resource: component chart values and deployment settings merged over service values Secrets and profile metadata. Set service enabled flags in the top-level services map; they become spec.services. |
| remoteInfra.enabled | bool | `false` | Enables reconciliation of PlatformMesh resources on remote clusters |
| remoteInfra.secretKey | string | `"kubeconfig"` |  |
| remoteInfra.secretName | string | `"platform-mesh-kubeconfig"` | Name of the secret containing the kubeconfig for remote cluster access where the PlatformMesh resources will be deployed |
| remoteRuntime.enabled | bool | `false` | Enables deployment to remote clusters. Set to true if the operator is not deployed on the same cluster where the Infra artifacts will be created. |
| remoteRuntime.infra.secretKey | string | `"kubeconfig"` |  |
| remoteRuntime.infra.secretName | string | `"platform-mesh-secret"` | Name of the secret containing Runtime cluster kubeconfig |
| remoteRuntime.secretKey | string | `"kubeconfig"` |  |
| remoteRuntime.secretName | string | `"platform-mesh-secret"` | Name of the secret containing the kubeconfig for the cluster where the created Infra artifacts will be created. NOTE: target deployment will always be same as the cluster where the Platform Mesh resource lives. |
| services.account-operator.enabled | bool | `true` |  |
| services.account-operator.values | object | `{}` | Chart values stored in the values-account-operator Secret. |
| services.cnpg-operator.enabled | bool | `false` |  |
| services.cnpg-operator.values | object | `{}` | Chart values stored in the values-cnpg-operator Secret. |
| services.extension-manager-operator.enabled | bool | `true` |  |
| services.extension-manager-operator.values | object | `{}` | Chart values stored in the values-extension-manager-operator Secret. |
| services.extension-manager-virtual-workspace.enabled | bool | `true` |  |
| services.extension-manager-virtual-workspace.values | object | `{}` | Chart values stored in the values-extension-manager-virtual-workspace Secret. |
| services.iam-service.enabled | bool | `true` |  |
| services.iam-service.values | object | `{}` | Chart values stored in the values-iam-service Secret. |
| services.iam-ui.enabled | bool | `true` |  |
| services.iam-ui.values | object | `{}` | Chart values stored in the values-iam-ui Secret. |
| services.infra.enabled | bool | `true` |  |
| services.infra.values | object | `{"cnpg":{"enabled":true},"gatewayApi":{"enabled":true},"kcp":{"shards":[{"name":"nereus"},{"name":"triton"}]},"keycloak":{"operator":{"enabled":true}}}` | Infra chart values stored in the values-infra Secret. |
| services.kcp-operator.enabled | bool | `true` |  |
| services.kcp-operator.values | object | `{}` | Chart values stored in the values-kcp-operator Secret. |
| services.keycloak-operator.enabled | bool | `false` |  |
| services.keycloak-operator.values | object | `{}` | Chart values stored in the values-keycloak-operator Secret. |
| services.kubernetes-graphql-gateway.enabled | bool | `true` |  |
| services.kubernetes-graphql-gateway.values | object | `{"gatewayApi":{"enabled":true},"kubeConfig":{"enabled":true,"secretName":"kubernetes-graphql-gateway-kubeconfig"},"sentry":{"environment":"dev"}}` | Chart values stored in the values-kubernetes-graphql-gateway Secret. |
| services.marketplace-ui.enabled | bool | `true` |  |
| services.marketplace-ui.values | object | `{}` | Chart values stored in the values-marketplace-ui Secret. |
| services.marketplace.enabled | bool | `true` |  |
| services.marketplace.values | object | `{}` | Chart values stored in the values-marketplace Secret. |
| services.observability.enabled | bool | `false` |  |
| services.observability.values | object | `{}` | Chart values stored in the values-observability Secret. |
| services.openfga.enabled | bool | `true` |  |
| services.openfga.values | object | `{"autoscaling":{"enabled":false},"checkQueryCache":{"enabled":true,"limit":10000,"ttl":"10s"},"datastore":{"applyMigrations":true,"engine":"postgres","existingSecret":"cnpg-openfga-user","maxOpenConns":30,"migrationType":"initContainer","migrations":{"image":{"pullPolicy":"Always","repository":"groundnuty/k8s-wait-for","tag":"v2.0"}},"secretKeys":{"passwordKey":"password","usernameKey":"username"},"uri":"postgres://platform-mesh-pg-rw.platform-mesh-system.svc.cluster.local:5432/openfga?sslmode=verify-full&sslrootcert=/etc/openfga/cnpg-ca/ca.crt"},"extraEnvVars":[{"name":"OPENFGA_EXPERIMENTALS","value":"enable-list-users"}],"extraVolumeMounts":[{"mountPath":"/etc/openfga/cnpg-ca","name":"cnpg-ca","readOnly":true}],"extraVolumes":[{"name":"cnpg-ca","secret":{"items":[{"key":"ca.crt","path":"ca.crt"}],"secretName":"platform-mesh-pg-ca"}}],"image":{"tag":"v1.11.2"},"log":{"level":"info"},"migrate":{"annotations":{"sidecar.istio.io/inject":"false"},"extraVolumeMounts":[{"mountPath":"/etc/openfga/cnpg-ca","name":"cnpg-ca","readOnly":true}],"extraVolumes":[{"name":"cnpg-ca","secret":{"items":[{"key":"ca.crt","path":"ca.crt"}],"secretName":"platform-mesh-pg-ca"}}],"repository":"openfga/openfga"},"podAnnotations":{"traffic.sidecar.istio.io/excludeInboundPorts":"2112"},"postgresql":{"enabled":false},"replicaCount":1,"telemetry":{"trace":{"enabled":false,"otlp":{"endpoint":"observability-opentelemetry-collector.openmfp-observability.svc.cluster.local:4317","tls":{"enabled":false}}}}}` | Chart values stored in the values-openfga Secret. |
| services.pm-authentication-operator.enabled | bool | `true` |  |
| services.pm-authentication-operator.values | object | `{}` | Chart values stored in the values-pm-authentication-operator Secret. |
| services.pm-keycloak-operator.enabled | bool | `true` |  |
| services.pm-keycloak-operator.values | object | `{}` | Chart values stored in the values-pm-keycloak-operator Secret. |
| services.pm-openfga-authz-webhook.enabled | bool | `true` |  |
| services.pm-openfga-authz-webhook.values | object | `{}` | Chart values stored in the values-pm-openfga-authz-webhook Secret. |
| services.pm-openfga-operator.enabled | bool | `true` |  |
| services.pm-openfga-operator.values | object | `{}` | Chart values stored in the values-pm-openfga-operator Secret. |
| services.portal.enabled | bool | `true` |  |
| services.portal.values | object | `{}` | Chart values stored in the values-portal Secret. |
| services.provider-operator.enabled | bool | `true` |  |
| services.provider-operator.values | object | `{}` | Chart values stored in the values-provider-operator Secret. |
| services.terminal-controller-manager.enabled | bool | `false` |  |
| services.terminal-controller-manager.values | object | `{}` | Chart values stored in the values-terminal-controller-manager Secret. |
| tracing.collector.endpoint | string | `"observability-opentelemetry-collector.observability.svc.cluster.local:4317"` |  |
| tracing.enabled | bool | `false` |  |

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
