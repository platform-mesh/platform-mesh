# platform-mesh-operator

A Helm chart to automate bootstrapping of new environment

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Service selection

Set `services.<service-name>.enabled` to enable or disable a service:

```shell
helm upgrade platform-mesh-operator ./charts/platform-mesh-operator \
  --namespace platform-mesh-system --reuse-values \
  --set services.marketplace.enabled=false \
  --set services.terminal-controller-manager.enabled=true
```

## Installation profiles

`production` uses public DNS and the production topology. `kind` uses smaller
backend resource requests and one cache/proxy replica for local development.
Both include frontend components.

## Profile lifecycle

With `ocm.enabled=true`, Helm creates `platform-mesh-profile` once during install,
if the ConfigMap does not already exist. Upgrades do not create or update it, even
when `ocm.profile`, gateway values, or the bundled profile contents change. Maintain
the profile explicitly in your own configuration or GitOps source after installation.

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
| componentsInit | bool | `false` | Let the components install their own objects into kcp, in an init container. The operator then creates the workspaces and applies the wiring only, and writes each component's kubeconfig Secret for a ServiceAccount `<component>-operator` that is admin of root:platform-mesh-system and of nothing else; it stays the only holder of kcp admin. Set `init.enabled: true` in the values of the component charts of the profile along with it |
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
| gateway.clusterIP | string | `""` | ClusterIP of the gateway controller Service. Required with the kind profile for its shared host aliases; production uses public DNS. |
| gateway.port | int | `8443` | External HTTPS port exposed by the Gateway. |
| idp.allowUnverifiedEmails | bool | `false` | Development only: accept logins of users whose email is not verified, for installations without an SMTP server. Enables the `feature-disable-email-verification` toggle on the PlatformMesh resource and, on Helm install, `idp.allowUnverifiedEmails` in the profile. Must be false in production. |
| idp.registrationAllowed | bool | `false` |  |
| idp.setDefaultPassword | bool | `false` | Development only: give invited users the temporary password `password`, for installations without an SMTP server to send the invitation with. Sets `idp.setDefaultPassword` in the profile on Helm install. Must be false in production. |
| image.digest | string | `""` | The image digest (when set, overrides tag: registry/repository@digest) |
| image.registry | string | `"ghcr.io"` | The image registry |
| image.repository | string | `"platform-mesh/platform-mesh/platform-mesh-operator"` | The image repository path (without registry) |
| infra.deploymentTechnology | string | `"fluxcd"` | Deployment technology used for infrastructure and components: fluxcd or argocd. |
| istio.enabled | bool | `false` |  |
| jwt.userIdClaim | string | `"email"` |  |
| kcp | object | `{"frontProxyPort":null}` | kcp connectivity configuration (used when ocm.enabled=true). |
| kcp.frontProxyPort | string | `nil` | Internal kcp front-proxy Service port; empty uses gateway.port, matching the derived FrontProxy external port. |
| log.level | string | `"info"` | log level. Permissible values: debug, info, warn, error |
| ocm | object | `{"bundledTrustedRoot":true,"component":{"name":"platform-mesh"},"enabled":false,"installSigningCertificate":true,"profile":"production","repo":{"name":"platform-mesh"},"repository":"ghcr.io/platform-mesh","signatureName":"platform-mesh","signingIdentity":"","signingIssuer":"https://token.actions.githubusercontent.com","version":"0.5.2"}` | When enabled, manages the OCM Repository/Component CRs and the PlatformMesh CR, and creates the profile ConfigMap once on Helm install if absent. Helm upgrades preserve the existing profile. Disable to supply PlatformMesh resources from a separate GitOps source. |
| ocm.bundledTrustedRoot | bool | `true` | Verify keyless signatures with the Sigstore trusted root bundled in the chart, without access to Sigstore. Set to false to have the OCM controller fetch the current trusted root instead. |
| ocm.component.name | string | `"platform-mesh"` | Name of the OCM Component resource referenced by PlatformMesh.spec.ocm. |
| ocm.enabled | bool | `false` | Enable the bundled installation resources. Keep enabled on upgrades to continue managing the OCM and PlatformMesh resources. |
| ocm.installSigningCertificate | bool | `true` | Set to false when the OCM component is signed by a different trusted key, the Secret ocm-signing-public-cert must then exist with a .ocmconfig key verifying ocm.signatureName. |
| ocm.profile | string | `"production"` | Initial profile, applied only on Helm install when no profile ConfigMap exists. Changes on upgrade do not update the profile. `production` assumes the infrastructure prerequisites already exist; `kind` includes the full local installation. |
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
| platformMesh.values | object | `{}` | `spec.values` of the PlatformMesh resource: component chart values and deployment settings merged over the profile. Set service enabled flags in the top-level services map; they become spec.services. |
| remoteInfra.enabled | bool | `false` | Enables reconciliation of PlatformMesh resources on remote clusters |
| remoteInfra.secretKey | string | `"kubeconfig"` |  |
| remoteInfra.secretName | string | `"platform-mesh-kubeconfig"` | Name of the secret containing the kubeconfig for remote cluster access where the PlatformMesh resources will be deployed |
| remoteRuntime.enabled | bool | `false` | Enables deployment to remote clusters. Set to true if the operator is not deployed on the same cluster where the Infra artifacts will be created. |
| remoteRuntime.infra.secretKey | string | `"kubeconfig"` |  |
| remoteRuntime.infra.secretName | string | `"platform-mesh-secret"` | Name of the secret containing Runtime cluster kubeconfig |
| remoteRuntime.secretKey | string | `"kubeconfig"` |  |
| remoteRuntime.secretName | string | `"platform-mesh-secret"` | Name of the secret containing the kubeconfig for the cluster where the created Infra artifacts will be created. NOTE: target deployment will always be same as the cluster where the Platform Mesh resource lives. |
| services.account-operator.enabled | bool | `true` |  |
| services.cnpg-operator.enabled | bool | `false` |  |
| services.extension-manager-operator.enabled | bool | `true` |  |
| services.extension-manager-virtual-workspace.enabled | bool | `true` |  |
| services.iam-service.enabled | bool | `true` |  |
| services.iam-ui.enabled | bool | `true` |  |
| services.infra.enabled | bool | `true` |  |
| services.kcp-operator.enabled | bool | `true` |  |
| services.keycloak-operator.enabled | bool | `false` |  |
| services.kubernetes-graphql-gateway.enabled | bool | `true` |  |
| services.marketplace-ui.enabled | bool | `true` |  |
| services.marketplace.enabled | bool | `true` |  |
| services.observability.enabled | bool | `false` |  |
| services.openfga.enabled | bool | `true` |  |
| services.pm-keycloak-operator.enabled | bool | `true` |  |
| services.pm-openfga-authz-webhook.enabled | bool | `true` |  |
| services.pm-openfga-operator.enabled | bool | `true` |  |
| services.portal.enabled | bool | `true` |  |
| services.terminal-controller-manager.enabled | bool | `false` |  |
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
