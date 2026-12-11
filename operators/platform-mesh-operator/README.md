> [!WARNING]
> This Repository is under development and not ready for productive use. It is in an alpha stage. That means APIs and concepts may change on short notice including breaking changes or complete removal of apis.

# platform-mesh-operator

The platform-mesh-operator bootstraps and reconciles platform-mesh environments. It reconciles a `Kind: PlatformMesh` resource which looks like this:

```yaml
apiVersion: core.platform-mesh.io/v1alpha1
kind: PlatformMesh
metadata:
  name: platform-mesh-sample
  namespace: platform-mesh-system
spec:
  kcp:
    providerConnections:
    - endpointSliceName: core.platform-mesh.io
      path: root:platform-mesh-system
      secret: platform-mesh-operator-kubeconfig
      adminAuth: true
```

## PlatformMesh Resource Configuration

The `PlatformMesh` resource provides a comprehensive way to configure your platform-mesh environment. Below is a detailed explanation of each section and field available in the resource specification:

### Profile ConfigMap

The operator reads deployment metadata from a profile ConfigMap. By default it looks for a ConfigMap named `<instance-name>-profile` in the instance namespace. This can be overridden:

```yaml
spec:
  profileConfigMap:
    name: platform-mesh-profile
    namespace: platform-mesh-system
```

The PlatformMesh resource and its profile ConfigMap are linked by naming convention: a PlatformMesh instance named `foo` in namespace `bar` expects a ConfigMap named `foo-profile` in the same namespace. Alternatively, use `spec.profileConfigMap` to point to a specific ConfigMap by name and namespace. Both resources must live on the same cluster (the runtime cluster in remote deployments).

The ConfigMap must contain a `profile.yaml` key with two top-level sections: `infra` and `components`. The operator renders Go templates inside the profile at reconcile time, substituting variables like `{{ .baseDomainPort }}` and `{{ .baseDomain }}` from the exposure configuration.

Legacy prerequisite values in the separate `infra` section remain supported.

### Service Values Secrets

Configure each service through the operator chart's `services.<service>.values` map:

```yaml
services:
  openfga:
    enabled: true
    values:
      replicaCount: 1
```

Helm stores those values in an `Opaque` Secret named `values-openfga`, with a `values.yaml` key. The chart creates a Secret for every service in its `services` map, including disabled services and when `ocm.enabled=false`. Secrets live in the PlatformMesh namespace on the operator's runtime cluster, even when deployment resources live on another cluster or in another namespace.

The operator reads and watches `values-*` Secrets labelled `platform-mesh.io/service-values: "true"`, resolves supported template substitutions and writes the merged values inline into HelmRelease `spec.values` or Application `spec.source.helm.values`. A missing or unlabelled Secret supplies empty values; a labelled Secret requires a `values.yaml` key containing a YAML mapping. All configuration Secret changes trigger reconciliation, including metadata changes and adding or removing the label.

Quickstart and Tilt apply the bundled kind overlay automatically. For manual kind installations, pass `--values charts/platform-mesh-operator/files/kind-values.yaml` before your own values file. Upgrade the operator image and chart together, and transfer customized profile service values into Helm overrides before upgrading. Existing retained profile ConfigMaps remain in place. Helm values are the supported source for service configuration; configuration Secrets remain mutable Kubernetes objects.

### Exposure Configuration

The `exposure` section configures how services are exposed externally. All fields are optional; when unset, the operator falls back to the local-development defaults shown below.

```yaml
spec:
  exposure:
    baseDomain: example.com          # Base domain for exposure (default: portal.localhost)
    port: 443                        # Port to expose services on (default: 8443)
    protocol: https                  # Protocol, http or https (default: https)
```

| Field | Type | Default | Description |
|---|---|---|---|
| `baseDomain` | string | `portal.localhost` | Base domain the platform is served on. |
| `port` | int | `8443` | External port. Standard ports 80/443 are omitted from `baseDomainPort`. |
| `protocol` | string | `https` | URL scheme used for externally exposed services. |

The in-cluster ClusterIP used to pin service host aliases is an operator-level deployment
setting rather than an API field; it is configured via the `--gateway-service-cluster-ip`
(default `10.96.188.4`) operator flag.

These values are the single source of truth for the exposure-derived template variables (see [Template Variables](#template-variables)); the operator computes the derived vars (`baseDomainPort`, `baseDomainWithPort`, `internalFrontProxyUrl`) from them.

### KCP Configuration

The `kcp` section manages KCP (Kubernetes Control Plane) setup and connections:

#### Provider Connections

Provider connections define how platform-mesh connects to provider workspaces:

```yaml
spec:
  kcp:
    providerConnections:
    - endpointSliceName: core.platform-mesh.io   # APIExportEndpointSlice name (for admin auth)
      path: root:platform-mesh-system            # Path in KCP workspace hierarchy
      secret: provider-kubeconfig                # Secret to store kubeconfig
      adminAuth: true                            # Use admin cert-based auth (default: false)

    # Scoped provider connections (uses ServiceAccount token + RBAC from APIExport)
    - apiExportNames: [core.platform-mesh.io]    # APIExport names (for scoped auth)
      path: root:platform-mesh-system
      secret: scoped-kubeconfig
      adminAuth: false                           # Use scoped kubeconfig

    # Read-only scoped connection: get, list and watch only
    - apiExportNames: [core.platform-mesh.io]
      path: root:platform-mesh-system
      secret: scoped-readonly-kubeconfig
      readOnly: true                             # Not allowed together with adminAuth: true

    # Additional provider connections
    extraProviderConnections:
    - endpointSliceName: auxiliary.platform-mesh.io
      path: root:auxiliary-system
      secret: auxiliary-kubeconfig
```

#### Extra Workspaces

```yaml
spec:
  kcp:
    extraWorkspaces:
    - path: "root:orgs:my-new-workspace"
      type:
        name: "universal"
        path: "root"
```

#### Default API Bindings

Configure additional default API bindings for workspaces:

```yaml
spec:
  kcp:
    extraDefaultAPIBindings:
    - workspaceTypePath: root:types
      export: services
      path: root:exports
```

### OCM Configuration

The `ocm` section configures Open Component Model integration:

```yaml
spec:
  ocm:
    repo:
      name: platform-mesh              # Repository name (defaults to "platform-mesh")
    component:
      name: platform-mesh              # Component name (defaults to "platform-mesh")
    referencePath:                     # Path of references to follow
    - name: core
```

### Values and InfraValues

Custom values can be provided for components and infra respectively:

```yaml
spec:
  values:
    key1: value1
  infraValues:
    key2: value2
```

`spec.values` is merged over service values Secrets. The legacy `spec.infraValues` field has no implementation in this phase.

### Authentication

Users authenticate with OIDC tokens. kcp trusts no issuer globally: every
issuer is trusted per workspace, through a
WorkspaceAuthenticationConfiguration in `root:orgs`. There is one for
`root:orgs` itself and one per organization, in every setup:

| | Keycloak (default) | External issuer |
|---|---|---|
| Issuer of an organization | the organization's realm | the one issuer, shared by all organizations |
| What separates organizations | the issuer | a group in the token, `organizationGroupPrefix` followed by the organization's name |
| Issuer of `root:orgs` | the `welcome` realm | the same issuer, without a group |
| Who publishes the organization's issuer in its AccountInfo | pm-keycloak-operator | account-operator |
| Invites, user management (iam-service) | yes | no |

The parts and who owns them:

- `orgs-authentication`, the configuration of `root:orgs`, where users list
  and create organizations before they are in one: rendered by this operator.
- The configuration of an organization, named after it: created by the
  [pm-authentication-operator](../pm-authentication-operator) from
  `spec.oidc` of the organization's AccountInfo. That field is the contract
  between whatever provides identity and the rest of Platform Mesh; see the
  pm-authentication-operator for its fields.

Outside of the organizations and `root:orgs`, for example in `root`, only
kcp's own credentials (client certificates, service accounts) authenticate.

#### External issuer

An external OIDC issuer replaces Keycloak as the identity provider of kcp and the portal:

```yaml
spec:
  featureToggles:
  - name: feature-disable-keycloak
  authentication:
    oidc:
      issuerURL: https://issuer.example.com/dex
      clientID: platform-mesh
      usernameClaim: email    # default
      groupsClaim: groups     # default
      usernamePrefix: ""      # optional
      groupsPrefix: ""        # optional
      organizationGroupPrefix: ""   # optional
```

All organizations share that issuer, so the issuer alone does not tell them
apart. Membership in an organization is a group of the issuer:
`organizationGroupPrefix` followed by the organization's name. kcp accepts a
token in the workspaces of the organization `acme` only if its groups claim
contains that group, and only members of the group can create `acme`. kcp
administrators are exempt from the latter.

Trusting the issuer globally would let every user of the issuer into every
workspace. Instead:

- `orgs-authentication` trusts it for `clientID` and `kubectlClientID`,
  without a group: every user of the issuer can list the organizations;
- the configuration of each organization trusts it with the group rule. The
  account-operator publishes the same issuer in every organization's
  AccountInfo.

What the identity provider has to deliver:

- the groups of a user in the claim named by `groupsClaim`, as a list or a
  single string, in the tokens of the portal and of kubeconfigs. Clients have
  to request the scope that adds it (`groups` for Dex): `kubectlScopes` for
  kubeconfigs, the environment variable `OIDC_SCOPE` of the portal
  (`extraEnvVars` of its chart) for the portal. The operator does not set
  the latter;
- a group per organization, with its members. Platform Mesh does not create
  or change groups in the identity provider.

A token without the organization's group gets `401 Unauthorized` in the
organization, not `403`: kcp does not authenticate it there at all.

The operator turns the block into values of these services, when they are configured:

| Service | Values |
|---------|--------|
| `account-operator` | `oidc`: `issuerUrl`, `clients` (`kubectl`, and `portal` when the two client IDs differ), `clientSecretRefs`, `scopes`; `webhooks.requireOrganizationGroup`, `webhooks.organizationGroupPrefix` |
| `pm-authentication-operator` | `requireOrgGroup`, `orgGroupPrefix`, `jwt.userIdClaim`, `jwt.groupClaim`, `jwt.userPrefix`, `jwt.groupPrefix` |
| `portal` | `auth.default.discoveryUrl`: `<issuerURL>/.well-known/openid-configuration` |

They are merged over service values Secrets and below `spec.values`, which keeps the last word.
The issuer's certificate authority is the CA of the domain certificate
(`oidc.caFileRef` of the account-operator chart for the organizations).

`kcp.auth.oidc` of the infra chart is no longer set and not supported with
Platform Mesh: an issuer trusted there is accepted in every workspace and
bypasses the group rule. Upgrading an installation that used
`spec.authentication.oidc` before: see
[docs/deployment/migration-v26.12/shared-issuer-organization-groups.md](../../docs/deployment/migration-v26.12/shared-issuer-organization-groups.md).

`spec.authentication.oidc` without `feature-disable-keycloak` is refused:
Keycloak and an external issuer are alternatives.

### Feature Toggles

Certain features can be enabled or disabled using feature toggles in the PlatformMesh resource specification:

```yaml
spec:
  featureToggles:
  - name: "<feature-name>"
    parameters:
      key: value
```

When `feature-disable-openfga` or `feature-disable-keycloak` is set, explicitly
enabled conflicting services or chart flags in the merged Secret values and
`spec.values` cause deployment refusal. After validation, the operator injects
`false` for that feature's chart flags so Helm defaults cannot enable it.
When the corresponding disable toggle is unset, no override is injected and
the configured Helm values or chart defaults apply.

#### Available Feature Toggles

| Feature Toggle Name | Description |
|---------------------|-------------|
| `feature-enable-getting-started` | Applies the ContentConfiguration resources required for the Getting Started UI page |
| `feature-accounts-in-accounts` | Applies the ContentConfiguration resources for displaying accounts within the account context |
| `feature-enable-account-iam-ui` | Applies the ContentConfiguration resources for the IAM UI Members section at the account level |
| `feature-disable-email-verification` | Disables email verification requirement in WorkspaceAuthenticationConfiguration |
| `feature-disable-contentconfigurations` | Disables loading of all ContentConfiguration manifests during KCP setup |
| `feature-disable-idp-webhook` | - Disables the IDP validating webhook. This removes important security validation for IdentityProviderConfiguration resources. Production deployments should run with this webhook enabled. With `--subroutines-kcp-setup-components-init` the pm-keycloak-operator registers the webhook itself: set `webhooks.enabled=false` on its chart instead, this toggle then has no effect. |
| `feature-disable-openfga` | Runs Platform Mesh without OpenFGA: the `openfga`/`provider-openfga` APIExports and bindings, the `orgs` Store, the `openfga` WorkspaceType on organizations and accounts and the ReBAC authorization webhook kubeconfig are not applied. Explicitly enabled `openfga`, `pm-openfga-operator`, `pm-openfga-authz-webhook`, `iam-service`, `iam-ui` or kcp's authorization webhook cause deployment refusal. Omitted chart flags are disabled automatically. Disabling the `openfga` service removes its HelmRelease only, the CNPG `openfga` role and database keep the data. |
| `feature-disable-keycloak` | Runs Platform Mesh without the Keycloak identity provider: the `welcome` IdentityProviderConfiguration, the `orgs-authentication` WorkspaceAuthenticationConfiguration and the IDP validating webhook are not applied. Platform Mesh then neither configures nor maintains an identity provider, users authenticate through the external IdPs configured on the instance. Explicitly enabled `pm-keycloak-operator`, `iam-service`, `iam-ui` or Keycloak instance cause deployment refusal. Omitted chart flags are disabled automatically. Disabling the instance removes the Keycloak CR only, the CNPG `keycloak` role and database keep the data. |

### Wait Configuration

The wait behavior can be customized through the `spec.wait` section:

```yaml
spec:
  wait:
    resourceTypes:
    - apiVersions:
        versions: ["v2"]
      groupKind:
        group: "helm.toolkit.fluxcd.io"
        kind: "HelmRelease"
      namespace: "default"
      labelSelector:
        matchExpressions:
        - key: "helm.toolkit.fluxcd.io/name"
          operator: In
          values: ["my-release"]
      conditionStatus: "True"
      conditionType: "Ready"
```

If `spec.wait` is not specified, the subroutine uses default configurations that wait for the `platform-mesh-operator-infra-components` HelmRelease to be ready.

## Configuration Flow

This section describes how operator-level configuration, the PlatformMesh CR, and the profile ConfigMap combine to produce downstream Kubernetes resources.

### Operator Configuration

The operator binary accepts the following CLI flags (defined in `internal/config/config.go`):

| Flag | Default | Description |
|------|---------|-------------|
| `--kcp-url` | _(none)_ | KCP cluster URL |
| `--kcp-namespace` | `platform-mesh-system` | KCP namespace |
| `--kcp-root-shard-name` | `root` | KCP root shard name |
| `--kcp-front-proxy-name` | `frontproxy` | KCP front-proxy name |
| `--kcp-front-proxy-port` | `8443` | KCP front-proxy port |
| `--kcp-cluster-admin-secret-name` | `kcp-cluster-admin-client-cert` | Cluster-admin secret name |
| `--idp-registration-allowed` | `false` | Allow IDP registration |
| `--controllers-provider-enabled` | `false` | Run the legacy Provider controller and its providers APIExport engagement instead of provider-operator; leave it off while provider-operator runs |
| `--subroutines-deployment-enabled` | `true` | Enable deployment subroutine |
| `--subroutines-deployment-enable-istio` | `true` | Enable Istio integration |
| `--authorization-webhook-secret-name` | `kcp-webhook-secret` | Authorization webhook secret name |
| `--authorization-webhook-secret-ca-name` | `pm-openfga-authz-webhook-cert` | Authorization webhook CA secret name |
| `--subroutines-kcp-setup-enabled` | `true` | Enable KCP setup subroutine |
| `--domain-certificate-ca-secret-name` | `domain-certificate` | Domain certificate CA secret name |
| `--domain-certificate-ca-secret-key` | `ca.crt` | Domain certificate CA secret key |
| `--subroutines-provider-secret-enabled` | `true` | Enable provider secret subroutine |
| `--subroutines-feature-toggles-enabled` | `false` | Enable feature toggles subroutine |
| `--subroutines-wait-enabled` | `true` | Enable wait subroutine |
| `--remote-runtime-kubeconfig` | _(none)_ | Kubeconfig for remote runtime cluster |
| `--remote-runtime-infra-secret-name` | _(none)_ | Secret name for FluxCD to reach runtime |
| `--remote-runtime-infra-secret-key` | _(none)_ | Secret key for FluxCD to reach runtime |
| `--remote-infra-kubeconfig` | _(none)_ | Kubeconfig for remote infra cluster |

### Helm Values → Secrets → Downstream Resources

The configuration flows through three layers:

```
Operator chart (services.<name>.values) → values-<name> Secret (values.yaml)   ← service configuration
        │
        ▼  OIDC defaults, then deep-merge (spec.Values overrides Secret values)
PlatformMesh CR (spec.values.services.<name>.values)                  ← per-instance overrides
        │
        ▼  Go template rendering + variable substitution
Go Templates (gotemplates/) → HelmRelease spec.values / ArgoCD Application helm.values
```

**Values Secrets** provide the base chart configuration for services. **Profile ConfigMaps** retain deployment metadata such as dependencies, target namespaces, chart sources and image mappings.

**PlatformMesh CR** (`spec.values`) provides **per-instance customization and overrides**. Values here are deep-merged over Secret values and OIDC defaults. Operator-owned exposure, KCP and feature inputs are applied afterward; OCM image versions are injected into the resulting deployment resource.

After merging, the combined values are processed through Go template rendering (resolving expressions like `{{ .baseDomain }}`) and then passed **1-to-1** to each service's downstream deployment resource:
- For **FluxCD**: the merged `services.<name>.values` map is set directly as the HelmRelease's `spec.values`
- For **ArgoCD**: the merged values are rendered into the Application's `spec.source.helm.values`

The profile has two top-level sections:

- `infra` — defines infrastructure components (cert-manager, etcd-druid, gateway-api) with their enabled state, intervals, namespaces, values
- `components` — defines application services with enabled state, chart source, dependsOn, syncWave, imageResources

### Merge Hierarchy

Service chart values are built with the following precedence (highest wins):

| Layer | Source | Applies to |
|-------|--------|-----------|
| 1 (highest) | OCM-managed image versions | Deployment resource values |
| 2 | Operator-owned exposure, KCP and feature inputs | First-party service values |
| 3 | `PlatformMesh.spec.values` | Service overrides |
| 4 | OIDC-derived defaults | Infra and portal |
| 5 (lowest) | `values-<service>` Secret | Service chart configuration |

For **infra templates** (`gotemplates/infra/infra`):
```
profile.infra (base) → TemplateVars → remote config (kubeConfigEnabled, etc.)
```

For **runtime templates** (`gotemplates/infra/runtime`):
```
profile.infra (base) → TemplateVars → spec.Values → spec.OCM → profile.components.services
```

For **component templates** (`gotemplates/components/infra` and `gotemplates/components/runtime`):
```
profile.components (metadata) + values Secrets → OIDC defaults → spec.Values.services → operator-owned inputs
```

### How Configuration Reflects on Downstream Resources

| Downstream Resource | Created by | Key configuration sources |
|--------------------|-----------|--------------------------|
| **HelmRelease** | `gotemplates/infra/infra/*.yaml` or `gotemplates/components/infra/helmreleases.yaml` | Profile deployment metadata, service values Secrets and CR overrides, legacy prerequisite values, remote kubeConfig |
| **OCIRepository** | ResourceSubroutine (from OCM Resource status) | OCM image reference and version from Resource `.status.resource.access.imageReference` |
| **HelmRepository** | ResourceSubroutine (from OCM Resource status) | Helm repo URL from Resource `.status.resource.access.helmRepository` |
| **GitRepository** | ResourceSubroutine (from OCM Resource status) | Git URL and ref from Resource `.status.resource.access.repository` |
| **ArgoCD Application** | `gotemplates/infra/infra/*.yaml` or `gotemplates/components/infra/applications.yaml` | Profile deployment metadata, service values Secrets and CR overrides, destinationServer, repoURL/targetRevision from ResourceSubroutine |
| **OCM Resource** | `gotemplates/infra/runtime/*.yaml` or `gotemplates/components/runtime/*.yaml` | OCM repo name, component name, referencePath from profile + spec.OCM |

## Architecture

The operator uses a subroutine-based architecture (`go.platform-mesh.io/subroutines`) with a lifecycle manager that executes subroutines **sequentially in a fixed order**. If any subroutine returns an error or explicitly stops the chain, the remaining subroutines are skipped and the reconcile loop is retried after a requeue interval.

### Subroutine Execution Order

The subroutines run in the following order on every reconcile:

1. **Deployment** — renders Go templates and applies infra/component resources (HelmReleases, ArgoCD Applications, OCM Resources)
2. **KcpSetup** — creates KCP workspaces and applies the manifests of the platform (`apis/static-assets/kcp/`) and of its components (`apis/static-assets/components/`), embedded in the binary, to them
3. **ProviderSecret** — creates workspace-scoped kubeconfig secrets for all `providerConnections`
4. **FeatureToggles** — applies feature-gated KCP manifests
5. **Wait** — waits for deployment resources (e.g., HelmReleases) to reach a ready state

The ordering is significant:

- **Deployment runs first** so that infra components (cert-manager, KCP operator, etc.) are applied before any subroutine that depends on them being available in the cluster.
- **KcpSetup runs before ProviderSecret** because the KCP workspaces must exist before kubeconfig secrets can be written into them.

### Go Templates

The operator renders deployment manifests directly from Go templates located in:
- `gotemplates/infra/` — infrastructure components (cert-manager, gateway-api, etcd-druid, kcp-operator)
- `gotemplates/components/` — application components (HelmReleases, OCM Resources for each service)

These templates combine profile deployment metadata with service values Secrets, CR overrides and exposure-derived template variables (`baseDomain`, `baseDomainPort`, `port`, `protocol`, `gatewayServiceClusterIP`, `internalFrontProxyUrl`). The gotemplates replace the previously used `platform-mesh-operator-components` and `platform-mesh-operator-infra-components` Helm charts.

### Deployment Technologies

The operator supports two deployment technologies (configured per-section in the profile):
- **FluxCD** (`fluxcd`): Creates HelmRelease and OCM Resource objects. FluxCD reconciles them into the cluster.
- **ArgoCD** (`argocd`): Creates ArgoCD Application objects. The ResourceSubroutine manages OCI repository references for ArgoCD.

### Templating

The operator uses Go's `text/template` package to render Kubernetes manifests from YAML template files. Templates are located under `gotemplates/` and compiled into the binary via `gotemplates/embed.go`, so a template change needs a rebuild.

#### Template Directory Structure

```
gotemplates/
├── infra/
│   ├── infra/           → Infrastructure HelmReleases / ArgoCD Applications (applied to infra cluster)
│   │   ├── cert-manager/helmrelease.yaml, application.yaml
│   │   ├── etcd-druid/application.yaml
│   │   ├── gateway-api/kustomization.yaml, application.yaml
│   │   └── appproject.yaml
│   └── runtime/         → OCM Resources + infra HelmReleases (routed per-GVK)
│       ├── cert-manager/resource.yaml, resource-*.yaml
│       ├── etcd-druid/resource.yaml, resource-image.yaml, helmrelease.yaml
│       └── gateway-api/resource.yaml
└── components/
    ├── infra/           → Service HelmReleases / ArgoCD Applications (applied to infra cluster)
    │   ├── helmreleases.yaml
    │   └── applications.yaml
    └── runtime/         → Service OCM Resources (applied to runtime cluster)
        ├── ocm-chart-resources.yaml
        └── ocm-image-resources.yaml
```

#### Template Rendering Flow

1. **Walk directory** — recursively traverse all `.yaml` files in the target directory
2. **Filter by deployment technology** — skip files based on the active technology:
   - ArgoCD: skips `helmrelease*.yaml` and `kustomization*.yaml`
   - FluxCD: skips `application*.yaml`
3. **Parse template** — parse the file as a Go template with the custom function map
4. **Execute template** — render with the merged template variables
5. **Split multi-document YAML** — split on `---` separators
6. **Post-process** — optionally preserve existing fields (e.g., ArgoCD source fields managed by ResourceSubroutine)
7. **Apply via Server-Side Apply** — apply each object to the target cluster with field manager `platform-mesh-deployment`

#### Template-to-Cluster Routing

| Template Directory | Target Cluster | Routing Logic |
|-------------------|---------------|---------------|
| `gotemplates/infra/infra/` | Infra | Applied directly to `clientInfra` |
| `gotemplates/infra/runtime/` | Mixed | OCM Resources (`delivery.ocm.software/v1alpha1`) → `clientRuntime`; everything else → `clientInfra` |
| `gotemplates/components/infra/` | Infra | Applied directly to `clientInfra` |
| `gotemplates/components/runtime/` | Runtime | Applied directly to `clientRuntime` |

#### Available Template Functions

| Function | Signature | Description |
|----------|-----------|-------------|
| `default` | `default <default> <value>` | Returns `default` if `value` is zero/empty |
| `toYaml` | `toYaml <value>` | Marshals value to a YAML string |
| `nindent` | `nindent <spaces> <string>` | Indents a multi-line string by N spaces with a leading newline |
| `or` | `or <a> <b>` | Returns `a` if non-zero, otherwise `b` |
| `and` | `and <a> <b>` | Returns true if both are non-zero |
| `not` | `not <value>` | Returns true if value is zero/empty |

#### Template Variables

**Infra templates** (`gotemplates/infra/infra/`) receive the profile's `infra` section merged with:

| Variable | Source | Target cluster |
|----------|--------|----------------|
| `releaseNamespace` | PlatformMesh instance namespace (e.g., `platform-mesh-system`) | Runtime — namespace where OCM Resource CRs are created |
| `deploymentNamespace` | Profile `infra.deploymentNamespace` (falls back to instance namespace) | Infra |
| `helmReleaseNamespace` | Same as `deploymentNamespace` | Infra — namespace where ArgoCD/Flux apps are created |
| `deploymentTechnology` | Profile or templateVars (`fluxcd` / `argocd`) |
| `kubeConfigEnabled` | `true` if `--remote-runtime-kubeconfig` is set |
| `kubeConfigSecretName` | `--remote-runtime-infra-secret-name` |
| `kubeConfigSecretKey` | `--remote-runtime-infra-secret-key` |
| `<component>.enabled` | From profile infra section (e.g., `.certManager.enabled`) |
| `<component>.values` | Helm values from profile |
| `baseDomain`, `baseDomainPort`, `port`, `protocol`, `internalFrontProxyUrl` | Exposure-derived (from `spec.exposure`; see [Exposure Configuration](#exposure-configuration)) |
| `gatewayServiceClusterIP` | Operator flag `--gateway-service-cluster-ip` (see [Exposure Configuration](#exposure-configuration)) |

**Component templates** (`gotemplates/components/`) receive:

| Variable | Source |
|----------|--------|
| `values` | Profile metadata + service values Secrets + spec.Values (contains `services` map) |
| `values.services.<name>.enabled` | Per-service enabled flag |
| `values.services.<name>.values` | Secret values merged with OIDC defaults, CR overrides and operator-owned inputs |
| `releaseNamespace` | PlatformMesh instance namespace |
| `deploymentNamespace` | Profile `components.deploymentNamespace` (falls back to instance namespace) |
| `kubeConfigEnabled` | Remote runtime flag |
| `kubeConfigSecretName` / `kubeConfigSecretKey` | Remote runtime secret ref |
| `deploymentTechnology` | `fluxcd` or `argocd` |
| `destinationServer` | ArgoCD destination (from profile's `components.destinationServer`) |
| `baseDomain` | From `spec.exposure.baseDomain` |
| `baseDomainPort` | `baseDomain` with `:port` suffix (omitted for ports 80/443) |
| `baseDomainWithPort` | `baseDomain` with `:port` suffix (omitted only for port 443) |
| `port` | From `spec.exposure.port` |
| `protocol` | From `spec.exposure.protocol` |
| `gatewayServiceClusterIP` | Operator flag `--gateway-service-cluster-ip` |
| `internalFrontProxyUrl` | In-cluster KCP front-proxy URL, derived from operator KCP config |

##### deploymentNamespace (Two-Cluster Setup)

When ArgoCD runs on a separate infra cluster, deployment CRs (Application / HelmRelease) must be created in a different namespace than where workloads deploy. Set `deploymentNamespace` in the profile to control where these CRs are placed:

```yaml
# profile.yaml
infra:
  deploymentNamespace: argocd-apps    # namespace on infra cluster where ArgoCD watches
  deploymentTechnology: argocd
components:
  deploymentNamespace: argocd-apps    # same — controls Application CR metadata.namespace
  services:
    my-service:
      enabled: true
      targetNamespace: platform-mesh-system  # where workloads actually deploy
```

Result: `metadata.namespace: argocd-apps` (where the CR lives), `spec.destination.namespace: platform-mesh-system` (where workloads deploy). If omitted, both default to the PlatformMesh CR namespace.

**Runtime templates** (`gotemplates/infra/runtime/` and `gotemplates/components/runtime/`) are applied to the **runtime cluster**. Use `releaseNamespace` for `metadata.namespace` of resources created here (not `helmReleaseNamespace`, which targets the infra cluster). Additionally receive:

| Variable | Source |
|----------|--------|
| `ocm.repo.name` | OCM repository name |
| `ocm.component.name` | OCM component name |
| `ocm.referencePath` | Reference path list |
| `services` | Merged services from profile.components |

#### Service Values as Templates

The operator resolves template strings in each service values Secret. Configure placeholders in the operator chart's service values; Helm serializes them without evaluating them:

```yaml
# Operator chart values
services:
  my-service:
    values:
      ingress:
        host: "my-service.{{ .baseDomain }}"
        port: "{{ .port }}"
```

Available service value variables include `baseDomain`, `baseDomainPort`, `baseDomainWithPort`, `port`, `protocol`, `gatewayServiceClusterIP` and `internalFrontProxyUrl`. Both `{{ .baseDomain }}` and `{{ .Values.baseDomain }}` syntax are supported. Profile metadata still supports its existing template context.

#### Template Syntax Examples

**Conditional rendering:**
```yaml
{{- if .certManager.enabled }}
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: {{ .certManager.name }}
{{- end }}
```

**Remote deployment kubeConfig injection:**
```yaml
{{- if $.kubeConfigEnabled }}
  kubeConfig:
    secretRef:
      name: {{ $.kubeConfigSecretName }}
      key: {{ $.kubeConfigSecretKey }}
{{- end }}
```

**Iterating over services (multi-document):**
```yaml
{{- range $service, $config := .values.services }}
{{- if $config.enabled -}}
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: {{ $service }}
spec:
  values:
{{ toYaml $config.values | nindent 4 }}
---
{{ end -}}
{{ end -}}
```

### Using External Cert-Manager

If cert-manager is already installed in your cluster (via ArgoCD, manual installation, or another operator), you can disable the platform-mesh-operator's cert-manager deployment by setting `certManager.enabled: false` in your profile:

```yaml
# profile.yaml
infra:
  certManager:
    enabled: false
```

**Requirements:**

- Cert-manager CRDs must be installed: `issuers.cert-manager.io`, `certificates.cert-manager.io`
- Cert-manager controller must be running and processing Certificate resources
- The deployment name and namespace don't matter — the operator only validates CRDs exist

**How it works:**

The operator will:
- Skip creating HelmRelease/Application for cert-manager
- Validate that cert-manager CRDs are established
- Create its own Issuer and Certificate resources in `platform-mesh-system` for authorization webhooks
- Requeue if CRDs are not yet available

## Remote Deployment

The operator supports multi-cluster deployment where the operator process runs in a **local** cluster but manages resources on separate **runtime** and **infra** clusters.

```mermaid
graph LR
    subgraph Local["Local cluster"]
        OP["platform-mesh-operator"]
    end

    subgraph Runtime["Runtime cluster"]
        PM["PlatformMesh CR"]
        PROF["Profile ConfigMap"]
        KCP["kcp (RootShard, FrontProxy)"]
        OCM["OCM Resources"]
    end

    subgraph Infra["Infra cluster"]
        FLUX["FluxCD / ArgoCD"]
        HR["HelmReleases"]
        OCI["OCIRepositories"]
        APPS["ArgoCD Applications"]
    end

    OP -->|"reconciles (remote-runtime-kubeconfig)"| PM
    OP -->|"reads"| PROF
    OP -->|"creates OCM Resources"| OCM
    OP -->|"creates HelmReleases / Apps"| HR
    OP -->|"creates HelmReleases / Apps"| APPS
    FLUX -->|"deploys workloads via kubeConfig secret"| Runtime
```

### Cluster Roles

| Cluster | What lives there | Client used |
|---------|-----------------|-------------|
| **Local** | Operator pod, leader election | In-cluster config |
| **Runtime** | KCP (RootShard, FrontProxy), OCM Resources, PlatformMesh CR, profile ConfigMap | `clientRuntime` |
| **Infra** | FluxCD (HelmReleases, OCIRepositories, HelmRepositories) or ArgoCD (Applications, AppProjects) | `clientInfra` |

Remote deployment is considered when **Runtime** and **Infra** are different clusters. In a single-cluster deployment all three roles collapse into one cluster (`clientRuntime == clientInfra`).

When using remote deployment, the **PlatformMesh resource** and the **profile ConfigMap** must be created on the runtime cluster — the operator reconciles them remotely via `--remote-runtime-kubeconfig`.

### Enabling Remote Deployment

Remote deployment is activated by providing a kubeconfig path to the operator:

```
--remote-runtime-kubeconfig /path/to/runtime-kubeconfig
--remote-runtime-infra-secret-name <secret-name>
--remote-runtime-infra-secret-key <secret-key>
--remote-infra-kubeconfig /path/to/infra-kubeconfig
```

The check is simply whether a kubeconfig is set:

```go
func (r *RemoteClusterConfig) IsEnabled() bool {
    return r.Kubeconfig != ""
}
```

- `--remote-runtime-kubeconfig` — tells the operator to watch and reconcile PlatformMesh resources on a remote runtime cluster (KCP workspace). The manager's REST config points to this cluster. The PlatformMesh CR and profile ConfigMap live on this remote cluster.
- `--remote-infra-kubeconfig` — only needed when the operator does not run on the infra cluster (i.e., **Local** != **Infra**). Makes the operator create FluxCD/ArgoCD resources on a separate infra cluster instead of the local cluster.

### How Remote Differs from Local

| Aspect | Local (single-cluster) | Remote (multi-cluster) |
|--------|----------------------|----------------------|
| Manager REST config | In-cluster | `--remote-runtime-kubeconfig` |
| Infra client | Same as runtime | Separate `--remote-infra-kubeconfig` or in-cluster |
| HelmRelease spec | No `kubeConfig` field | Includes `spec.kubeConfig.secretRef` |
| ArgoCD Application | `destination.server: https://kubernetes.default.svc` | `destination.server` set to remote cluster endpoint via `destinationServer` profile field |
| OCM Resources | Applied locally | Applied to runtime cluster |
| FluxCD sources | Applied locally | Applied to infra cluster |

### Effect on Downstream Resources

When `--remote-runtime-kubeconfig` is provided, the following template variables are injected:

```yaml
kubeConfigEnabled: true
kubeConfigSecretName: <--remote-runtime-infra-secret-name>
kubeConfigSecretKey: <--remote-runtime-infra-secret-key>
```

**FluxCD HelmReleases** gain a `kubeConfig` block telling FluxCD to deploy to the remote runtime cluster:

```yaml
spec:
  kubeConfig:
    secretRef:
      name: <secret-name>
      key: <secret-key>
```

**ArgoCD Applications** use the `destinationServer` field from the profile to point to the remote cluster:

```yaml
spec:
  destination:
    server: https://remote-cluster-api:6443  # from profile's destinationServer
```

**OCM Resources** are always applied to the runtime cluster (where the OCM controller runs), regardless of remote mode.

### Known Issues and Limitations

- The operator currently supports only a **single remote deployment** — one runtime cluster and one infra cluster per operator instance. To manage multiple remote environments, deploy separate operator instances.

## Subroutines

The platform-mesh-operator processes the PlatformMesh resource through several subroutines:

### Deployment

The Deployment subroutine manages the deployment of platform-mesh components:

- Reads profile deployment metadata and service values Secrets, then renders Go templates from `gotemplates/infra/` and `gotemplates/components/`
- Creates OCM Resources, HelmReleases (or ArgoCD Applications) for each enabled service
- Manages authorization webhook secrets (issuer, certificate, KCP webhook secret with CA bundle)
- Waits for cert-manager to be ready before proceeding
- Optionally waits for Istio istiod and ensures the operator pod has an istio-proxy sidecar
- Waits for KCP `RootShard` and `FrontProxy` to become available

### KcpSetup

The KcpSetup subroutine handles initialization of the KCP environment:

- Creates workspaces based on paths in `providerConnections`
- Applies KCP manifests (APIExports, APIResourceSchemas, ContentConfigurations, etc.) from `apis/static-assets/kcp/` and, for every component the installation runs with, `apis/static-assets/components/<component>/` (all embedded into the binary; `kcpmanifests.Tree` composes them)
- With `--subroutines-kcp-setup-components-init` (chart value `componentsInit`), leaves the `init/` part of every component to the component: the operator applies the workspaces and the wiring only, and writes each component's `<component>-kubeconfig` Secret for a ServiceAccount `<component>-operator` that is admin of the component's workspace (`root:platform-mesh-system`) and of nothing else, instead of handing out kcp admin. The component charts run their `init` command in an init container with that kubeconfig when `init.enabled` is set. The operator is then the only holder of kcp admin
- Sets up API bindings as specified in `extraDefaultAPIBindings`
- Creates extra workspaces specified in `spec.kcp.extraWorkspaces`

### ProviderSecret

The ProviderSecret subroutine manages kubeconfig secrets for provider connections:

- **Admin auth mode** (`adminAuth: true`): Reads the admin kubeconfig from the `kubeconfig-kcp-admin` secret in the configured KCP namespace, resolves the endpoint URL from the APIExportEndpointSlice, appends the root CA, and writes the kubeconfig secret
- **Scoped auth mode** (`adminAuth: false`): Creates a ServiceAccount, ClusterRole, ClusterRoleBinding in the target workspace, generates a scoped kubeconfig with a bound token
- **Read-only scoped mode** (`readOnly: true`): Same as scoped mode, but the ClusterRole only allows `get`, `list` and `watch` on the exported resources and on `apiexports/content`, and leaves out the permission claims. Writes through the workspace or the APIExport virtual workspace are denied

### FeatureToggles

The FeatureToggles subroutine applies or removes KCP manifests based on enabled feature toggles:

- Reads manifests from `apis/static-assets/features/<feature-name>/` (embedded in the binary)
- Applies them to the appropriate KCP workspace paths
- Supports parameterized features via `parameters` map

### Wait

The Wait subroutine ensures specified resources are ready before marking reconciliation complete:

- Waits for resources to match specific conditions (e.g., HelmRelease with `Ready=True`)
- Uses configurable wait criteria from `spec.wait` or defaults
- Supports label selectors, namespace filtering, and custom condition types
- Supports status field path matching for non-standard resources

### Resource (ResourceSubroutine)

The Resource subroutine (in `pkg/subroutines/resource/`) manages OCM Resource objects for the deployment:

- Watches OCM Resource objects and reconciles them based on deployment technology
- For FluxCD: creates OCIRepository → HelmRelease chain with chartRef
- For ArgoCD: updates Application objects with resolved OCI repository URLs from OCM Resources
- Manages image version extraction and stores versions in the ImageVersionStore

#### Behavior selection: `repo` / `artifact`

Each OCM `Resource` declares what it represents via a `repo` and `artifact` value (read from annotations first, falling back to labels for backwards compatibility). The combination selects which update the subroutine performs:

| `repo` | `artifact` | Behavior |
|--------|-----------|----------|
| `oci` | `chart` | Create/update an `OCIRepository` |
| `git` | `chart` | Create/update a `GitRepository` |
| `helm` | `chart` | Create/update a `HelmRepository` + the target `HelmRelease`'s `chartRef` |
| `oci` or `helm` | `image` | Inject the image location into the target `HelmRelease`'s `spec.values` (see below) |

For ArgoCD, `artifact: chart` updates the Application's `targetRevision`/`repoURL`, and `artifact: image` updates the Application's Helm values instead.

#### Image localization

For `artifact: image` Resources, the subroutine writes the image's registry/repository/tag/digest into the target `HelmRelease`'s Helm values, sourced from the OCM component version's access information — never from chart defaults. This keeps air-gapped deployments pinned to the internal registry instead of falling back to a chart's public-registry default.

The OCM Resource must declare `spec.additionalStatusFields` with CEL expressions that resolve the image's OCI coordinates onto `status.additional.*`:

```yaml
apiVersion: delivery.ocm.software/v1alpha1
kind: Resource
metadata:
  labels:
    artifact: image
    repo: oci
    for: cert-manager
  annotations:
    path: image.tag        # optional, defaults to "image.tag"
spec:
  # ...
  additionalStatusFields:
    registry: resource.access.imageReference.toOCI().registry
    repository: resource.access.imageReference.toOCI().repository
    tag: resource.access.imageReference.toOCI().tag
    digest: resource.access.imageReference.toOCI().digest   # optional
```

When present, `registry`/`repository`/`digest` are written as siblings of the tag leaf (e.g. `image.registry`, `image.repository`, `image.digest` next to `image.tag`), and the tag itself is sourced from `status.additional.tag` when set, falling back to the resource version otherwise. Coordinates no longer present on a later reconcile are cleared, so a stale digest can never outlive a tag change.

Not every chart accepts a split `registry`/`repository`/`digest` shape. Some expect a single host-qualified `repository` string instead — openfga, kcp-operator, etcd-druid and opentelemetry-operator all do. Annotate those Resources with `image-ref: combined` to fold the registry into the repository (`registry/repository`) and omit `registry`/`digest` entirely; omit the `digest` CEL expression from `additionalStatusFields` in that case too.

There are two variants, and the second is the dangerous one. A chart with a strict `values.schema.json` (openfga sets `additionalProperties: false`) rejects the extra fields outright, so the release fails and the mistake is obvious. A chart without a schema — kcp-operator renders `image.repository` verbatim and have no `registry` field — silently drops the registry instead. The repository then carries no host and resolves against Docker Hub rather than the intended registry, which surfaces only as a failed pull, or not at all if that name happens to exist there.

Relevant annotations (all optional unless noted):

| Annotation | Default | Purpose |
|-----------|---------|---------|
| `for` | Resource's own name; namespace from the profile's `deploymentNamespace`, else the Resource's own | Target `HelmRelease`/Application, as `name` or `namespace/name` |
| `path` | `image.tag` | Dot-path under `spec.values` where the tag is written |
| `version-path` | `status.resource.version` | Dot-path on the Resource to fall back to when no localized tag is present |
| `image-ref` | _(split)_ | Set to `combined` for charts expecting a single host-qualified `repository` instead of separate `registry`/`repository` |
| `unsuspend` | _(none)_ | Set to `true` to clear `spec.suspend` on the target `HelmRelease` |

## Provider Bootstrap

Provider bootstrapping spans two controllers and two CRDs:

- **`Provider`** (reconciled by the Provider controller) — provisions a dedicated kcp workspace and issues a scoped kubeconfig for it. Owned by the service provider. Kcp-level only.
- **`ManagedProvider`** (reconciled by the platform-mesh controller) — a convenience API for the platform-mesh admin to onboard a platform-owned service end-to-end: creates the `Provider`, waits for it to be Ready, copies the kubeconfig into Platform Mesh's runtime cluster, and deploys the service operator there.

### Provider Resource

`Provider` is a kcp-level resource, watched by the Provider controller. Creating one provisions a dedicated workspace and a scoped kubeconfig. Once `status.phase` is `Ready`, it is the provider's responsibility to bootstrap their workspace resources (APIExports, schemas, etc.) using that kubeconfig, and to wire the kubeconfig into their service controllers. Afterwards, the provider can then watch their APIExport virtual workspace to reconcile consumers of the service.

```yaml
apiVersion: providers.platform-mesh.io/v1alpha1
kind: Provider
metadata:
  name: my-service
spec:
  # Optional — overrides the name, namespace, and key of the kubeconfig Secret.
  # Defaults to name: <Provider.Name>-provider-kubeconfig, namespace: default, key: kubeconfig.
  providerKubeconfigSecret:
    name: my-service-provider-kubeconfig
    namespace: default
    key: kubeconfig
  # Optional — override the kcp front-proxy host written into the kubeconfig.
  hostOverride: "https://frontproxy.example.com:8443"
status:
  phase: Ready
  providerKubeconfigSecretRef:
    name: my-service-provider-kubeconfig
    namespace: default
```

#### Provider Controller Subroutine Chain

| # | Subroutine | Action |
|---|-----------|--------|
| 1 | `ProviderWorkspaceSubroutine` | Creates a dedicated workspace under `root:providers` (e.g. `root:providers:wildwest-2cyb4oxml4sv8o3r`) |
| 2 | `ScopedKubeconfigSubroutine` | Inside the provider workspace, creates a ServiceAccount, cluster-admin ClusterRoleBinding, and a static token Secret; generates a kubeconfig from those credentials and writes a kubeconfig Secret into the workspace where the Provider lives |

### ManagedProvider Resource

`ManagedProvider` is a resource created by the platform-mesh admin. It is a convenience API for onboarding a platform-owned service. On the kcp side, it creates a `Provider` object in `root:providers:system` (overridable via `spec.provider`) and waits for it to reach `Ready`. On the runtime side, it copies the kubeconfig into Platform Mesh's runtime cluster so that service operators can reach their provider workspace, and finally deploys those operators.

```yaml
apiVersion: providers.platform-mesh.io/v1alpha1
kind: ManagedProvider
metadata:
  name: wildwest
  namespace: platform-mesh-system
spec:
  # Which PlatformMesh instance this ManagedProvider belongs to.
  platformMeshRef:
    name: platform-mesh

  # Service operators to deploy in Platform Mesh's runtime cluster.
  # Each OCM component is resolved and deployed as a Helm chart via FluxCD.
  runtimeDeployments:
  - ocm:
      componentName: wildwest-controller
      registry: ghcr.io/platform-mesh/helm-charts
      version: "0.1.0"
      values:
        kubeconfig:
          secretName: wildwest-provider-kubeconfig  # scoped kubeconfig copied by KubeconfigCopySubroutine
  - ocm:
      componentName: wildwest-portal
      registry: ghcr.io/platform-mesh/helm-charts
      version: "0.1.0"

  # If true, also deletes the Provider on the kcp side when ManagedProvider is deleted,
  # which cascades to delete the provider workspace and generated kubeconfig.
  cleanupOnDelete: false

  # Optional — where to store the provider kubeconfig Secret in Platform Mesh's runtime cluster.
  # Defaults to name: <ManagedProvider.Name>-provider-kubeconfig, key: kubeconfig.
  # providerKubeconfigSecret:
  #   name: wildwest-provider-kubeconfig
  #   key: kubeconfig

  # Optional — target a specific Platform Mesh runtime cluster. Defaults to the hosting cluster.
  # runtimeKubeconfigSecretName: platform-runtime-wildwest-kubeconfig

  # Optional — override the kcp front-proxy host in the generated kubeconfig.
  # providerHostOverride: https://root.kcp.localhost:31000

  # Optional — create the Provider in a different workspace (default: root:providers:system),
  # or adopt an already-existing Provider at the given path and name.
  # provider:
  #   path: root:orgs:org-a:demo-acc
  #   name: wildwest-platform
```

#### ManagedProvider Controller Subroutine Chain

| # | Subroutine | Action |
|---|-----------|--------|
| 1 | `WaitPlatformMeshSubroutine` | Waits for the referenced `PlatformMesh` to have its `Ready` condition `True` |
| 2 | `ProviderResourceSubroutine` | Creates (or adopts) the `Provider` resource at the specified kcp path (default: `root:providers:system`) |
| 3 | `WaitProviderSubroutine` | Polls the `Provider` until `status.phase == "Ready"` |
| 4 | `KubeconfigCopySubroutine` | Copies the kubeconfig Secret from the Provider's kcp workspace into Platform Mesh's runtime cluster; sets `status.providerKubeconfigSecretRef` |
| 5 | `DeploySubroutine` | Deploys each `spec.runtimeDeployments` entry into the target cluster (OCM components resolved and installed via FluxCD) |

## Releasing

The release is performed automatically through a GitHub Actions Workflow.
All the released versions will be available through access to GitHub (as any other Golang Module).

## Requirements

The platform-mesh-operator requires a installation of go. Checkout the [go.mod](go.mod) for the required go version and dependencies.

## Contributing

Please refer to the [CONTRIBUTING.md](CONTRIBUTING.md) file in this repository for instructions on how to contribute to Platform Mesh.

## Code of Conduct

Please refer to our [Code of Conduct](https://github.com/platform-mesh/.github/blob/main/CODE_OF_CONDUCT.md) for information on the expected conduct for contributing to Platform Mesh.

<p align="center"><img alt="Bundesministerium für Wirtschaft und Energie (BMWE)-EU funding logo" src="https://apeirora.eu/assets/img/BMWK-EU.png" width="400"/></p>
