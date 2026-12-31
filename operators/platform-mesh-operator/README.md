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

### Service Values Secrets

Configure each service through the operator chart's `services.<service>.values` map:

```yaml
services:
  openfga:
    enabled: true
    values:
      replicaCount: 1
```

Helm stores those values in an `Opaque` Secret named `values-openfga`, with a `values.yaml` key. The chart creates a Secret for every service in its `services` map, including disabled services and when `ocm.enabled=false`. Secrets live in the PlatformMesh namespace on the operator's runtime cluster, even when deployment resources live on another cluster.

The operator reads and watches `values-*` Secrets labelled `platform-mesh.io/service-values: "true"`, resolves supported template substitutions and writes the merged values inline into HelmRelease `spec.values` or Application `spec.source.helm.values`. A missing or unlabelled Secret supplies empty values; a labelled Secret requires a `values.yaml` key containing a YAML mapping. All configuration Secret changes trigger reconciliation, including metadata changes and adding or removing the label.

Quickstart and Tilt apply the bundled kind overlay automatically. For manual kind installations, pass `--values charts/platform-mesh-operator/files/kind-values.yaml` before your own values file. Upgrade the operator image and chart together. Built-in service defaults make infra depend on `kcp-operator` and set the observability HelmRelease's target namespace to `observability` in both production and kind installations. Dependencies on disabled services are removed. Existing retained profile ConfigMaps are ignored by the operator. Helm values are the supported source for service chart configuration; configuration Secrets remain mutable Kubernetes objects.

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
```

The operator turns it into values of two configured services:

| Service | Values |
|---------|--------|
| `infra` | `kcp.auth.oidc`: `enabled`, `issuerUrl`, `clientID`, `usernameClaim`, `groupsClaim`, `usernamePrefix`, `groupsPrefix` |
| `portal` | `auth.default.discoveryUrl`: `<issuerURL>/.well-known/openid-configuration` |

They are merged over service values Secrets and below `spec.values`, which keeps the last word.
The issuer's certificate authority is `kcp.auth.oidc.caFileRef` of the infra chart.

`spec.authentication.oidc` without `feature-disable-keycloak` is refused:
Keycloak and an external issuer are alternatives.

To retain member and role management without Keycloak, enable `iam-service` and `iam-ui` with `idm.provider: none`:

```yaml
spec:
  services:
    iam-service:
      enabled: true
    iam-ui:
      enabled: true
  values:
    iam-service:
      values:
        idm:
          provider: none
```

Without a user directory, users are identified by email only, `knownUsers` only lists existing role assignees and the caller, user names are not enriched, and role assignments do not trigger invitations or user provisioning.
An "Invite" in the IAM UI only records the role for that email address: no email is sent, and the role applies once the user logs in.

Role assignments are stored for the email address, and kcp's authorization checks them against the kcp username, so kcp must name users by their plain email address.
With kcp's OIDC enabled, the operator therefore refuses any `usernameClaim` other than `email` and any `usernamePrefix` other than empty or `-`, both in `spec.authentication.oidc` and in `infra.values.kcp.auth.oidc`, as well as `--oidc-username-claim`, `--oidc-username-prefix` and `--authentication-config` in the `extraArgs` of kcp's front-proxy, root shard and shards.
With another claim or a prefix, every role assigned through iam-service would be ignored, and so would the owner role of every organization created while kcp named users by email.
The operator cannot check identity providers configured elsewhere, such as a WorkspaceAuthenticationConfiguration: they must also map users to their email address.

### Authorization backend

Set `spec.authorization.backend` to `openfga` or `kube` when installing Platform Mesh.
The default is `openfga`. For Helm installations, set `platformMesh.authorization.backend`.

Both backends store direct grants in labelled Kubernetes bindings. Account roles use
ClusterRoleBindings in the account workspace. Namespace roles use RoleBindings in the
target namespace. IAM manages these bindings through the authorization API export.

With `openfga`, the authorization controller reconciles bindings into the organization's
OpenFGA store. With `kube`, kcp enforces the bindings directly. The controller supplies
the ClusterRoles and reconciles API export policies into provider workspace RBAC.
The operator leaves out the OpenFGA services, APIs and kcp authorization webhook in
`kube` installations.

The operator records the installed backend in `status.authorization.backend`. From
then on `spec.authorization.backend` is immutable: the API server rejects a change, and
removing the field counts as `openfga`. Changing the backend requires a new installation.

Replace the former `feature-disable-openfga` toggle with `spec.authorization.backend: kube`
when upgrading an existing kube installation.

The operator copies the roles of earlier releases from OpenFGA to role bindings, see
[Upgrade to binding-based authorization](../../docs/deployment/migration-v27.1/authorization-bindings.md).

### Feature Toggles

Certain features can be enabled or disabled using feature toggles in the PlatformMesh resource specification:

```yaml
spec:
  featureToggles:
  - name: "<feature-name>"
    parameters:
      key: value
```

When `feature-disable-keycloak` is set, explicitly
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
| `feature-disable-keycloak` | Runs Platform Mesh without the Keycloak identity provider: the `welcome` IdentityProviderConfiguration, the `orgs-authentication` WorkspaceAuthenticationConfiguration and the IDP validating webhook are not applied. Platform Mesh then neither configures nor maintains an identity provider, users authenticate through the external IdPs configured on the instance. Explicitly enabled `pm-keycloak-operator`, `iam-service` (unless `values.idm.provider` is `none`), `iam-ui` (when `iam-service` is disabled or uses Keycloak) or Keycloak instance cause deployment refusal. Omitted chart flags are disabled automatically. Disabling the instance removes the Keycloak CR only, the CNPG `keycloak` role and database keep the data. |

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

This section describes how operator-level configuration, the PlatformMesh CR, and service values Secrets combine to produce downstream Kubernetes resources.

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

**Values Secrets** provide the base chart configuration for services. Built-in service defaults supply deployment metadata and image mappings. Customize dependencies, target namespaces and chart sources through `spec.values.services.<name>`. Service enablement comes from `spec.services`.

**PlatformMesh CR** (`spec.values`) provides **per-instance customization and overrides**. Values here are deep-merged over Secret values and OIDC defaults. Operator-owned exposure, KCP and feature inputs are applied afterward; OCM image versions are injected into the resulting deployment resource.

After merging, the combined values are processed through Go template rendering (resolving expressions like `{{ .baseDomain }}`) and then passed **1-to-1** to each service's downstream deployment resource:
- For **FluxCD**: the merged `services.<name>.values` map is set directly as the HelmRelease's `spec.values`
- For **ArgoCD**: the merged values are rendered into the Application's `spec.source.helm.values`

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
TemplateVars → operator config → remote config (kubeConfigEnabled, etc.)
```

For **runtime templates** (`gotemplates/infra/runtime`):
```
TemplateVars → spec.Values → operator config → spec.OCM
```

For **component templates** (`gotemplates/components/infra` and `gotemplates/components/runtime`):
```
Built-in service metadata + values Secrets → OIDC defaults → spec.Values.services → operator-owned inputs
```

### How Configuration Reflects on Downstream Resources

| Downstream Resource | Created by | Key configuration sources |
|--------------------|-----------|--------------------------|
| **HelmRelease** | `gotemplates/infra/infra/*.yaml` or `gotemplates/components/infra/helmreleases.yaml` | Built-in service metadata, service values Secrets, CR overrides and remote kubeConfig |
| **OCIRepository** | ResourceSubroutine (from OCM Resource status) | OCM image reference and version from Resource `.status.resource.access.imageReference` |
| **HelmRepository** | ResourceSubroutine (from OCM Resource status) | Helm repo URL from Resource `.status.resource.access.helmRepository` |
| **GitRepository** | ResourceSubroutine (from OCM Resource status) | Git URL and ref from Resource `.status.resource.access.repository` |
| **ArgoCD Application** | `gotemplates/infra/infra/*.yaml` or `gotemplates/components/infra/applications.yaml` | Built-in service metadata, service values Secrets, CR overrides and repoURL/targetRevision from ResourceSubroutine |
| **OCM Resource** | `gotemplates/infra/runtime/*.yaml` or `gotemplates/components/runtime/*.yaml` | OCM repo name, component name, referencePath from service metadata and spec.OCM |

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

These templates combine built-in service metadata with service values Secrets, CR overrides and exposure-derived template variables (`baseDomain`, `baseDomainPort`, `port`, `protocol`, `gatewayServiceClusterIP`, `internalFrontProxyUrl`). The gotemplates replace the previously used `platform-mesh-operator-components` and `platform-mesh-operator-infra-components` Helm charts.

### Deployment Technologies

The operator supports two deployment technologies (configured with `--deployment-technology`):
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

**Infra templates** (`gotemplates/infra/infra/`) receive operator configuration and exposure-derived variables:

| Variable | Source | Target cluster |
|----------|--------|----------------|
| `releaseNamespace` | PlatformMesh instance namespace (e.g., `platform-mesh-system`) | Runtime — namespace where OCM Resource CRs are created |
| `helmReleaseNamespace` | PlatformMesh instance namespace | Infra — namespace where ArgoCD/Flux apps are created |
| `deploymentTechnology` | Operator configuration (`fluxcd` / `argocd`) |
| `kubeConfigEnabled` | `true` if `--remote-runtime-kubeconfig` is set |
| `kubeConfigSecretName` | `--remote-runtime-infra-secret-name` |
| `kubeConfigSecretKey` | `--remote-runtime-infra-secret-key` |
| `baseDomain`, `baseDomainPort`, `port`, `protocol`, `internalFrontProxyUrl` | Exposure-derived (from `spec.exposure`; see [Exposure Configuration](#exposure-configuration)) |
| `gatewayServiceClusterIP` | Operator flag `--gateway-service-cluster-ip` (see [Exposure Configuration](#exposure-configuration)) |

**Component templates** (`gotemplates/components/`) receive:

| Variable | Source |
|----------|--------|
| `values` | Built-in service metadata + service values Secrets + spec.Values (contains `services` map) |
| `values.services.<name>.enabled` | Per-service enabled flag |
| `values.services.<name>.values` | Secret values merged with OIDC defaults, CR overrides and operator-owned inputs |
| `releaseNamespace` | PlatformMesh instance namespace |
| `deploymentNamespace` | PlatformMesh instance namespace |
| `kubeConfigEnabled` | Remote runtime flag |
| `kubeConfigSecretName` / `kubeConfigSecretKey` | Remote runtime secret ref |
| `deploymentTechnology` | `fluxcd` or `argocd` |
| `baseDomain` | From `spec.exposure.baseDomain` |
| `baseDomainPort` | `baseDomain` with `:port` suffix (omitted for ports 80/443) |
| `baseDomainWithPort` | `baseDomain` with `:port` suffix (omitted only for port 443) |
| `port` | From `spec.exposure.port` |
| `protocol` | From `spec.exposure.protocol` |
| `gatewayServiceClusterIP` | Operator flag `--gateway-service-cluster-ip` |
| `internalFrontProxyUrl` | In-cluster KCP front-proxy URL, derived from operator KCP config |

Deployment CRs and their OCM Resources use the PlatformMesh instance namespace. Flux workloads can use a service-specific `targetNamespace` in `spec.values.services.<name>`.

**Runtime templates** (`gotemplates/infra/runtime/` and `gotemplates/components/runtime/`) are applied to the **runtime cluster**. Use `releaseNamespace` for `metadata.namespace` of resources created here (not `helmReleaseNamespace`, which targets the infra cluster). Additionally receive:

| Variable | Source |
|----------|--------|
| `ocm.repo.name` | OCM repository name |
| `ocm.component.name` | OCM component name |
| `ocm.referencePath` | Reference path list |
| `services` | Built-in services merged with Secret values and CR overrides |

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

Available service value variables include `baseDomain`, `baseDomainPort`, `baseDomainWithPort`, `port`, `protocol`, `gatewayServiceClusterIP` and `internalFrontProxyUrl`. Both `{{ .baseDomain }}` and `{{ .Values.baseDomain }}` syntax are supported. Deployment metadata in `spec.values.services` supports the same template context.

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

Install cert-manager through the prerequisites chart, or use an existing installation. The operator validates that its CRDs exist before creating Certificate resources.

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
    OP -->|"creates OCM Resources"| OCM
    OP -->|"creates HelmReleases / Apps"| HR
    OP -->|"creates HelmReleases / Apps"| APPS
    FLUX -->|"deploys workloads via kubeConfig secret"| Runtime
```

### Cluster Roles

| Cluster | What lives there | Client used |
|---------|-----------------|-------------|
| **Local** | Operator pod, leader election | In-cluster config |
| **Runtime** | KCP (RootShard, FrontProxy), OCM Resources, PlatformMesh CR, service values Secrets | `clientRuntime` |
| **Infra** | FluxCD (HelmReleases, OCIRepositories, HelmRepositories) or ArgoCD (Applications, AppProjects) | `clientInfra` |

Remote deployment is considered when **Runtime** and **Infra** are different clusters. In a single-cluster deployment all three roles collapse into one cluster (`clientRuntime == clientInfra`).

When using remote deployment, the **PlatformMesh resource** and its **service values Secrets** must be created on the runtime cluster — the operator reconciles them remotely via `--remote-runtime-kubeconfig`.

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

- `--remote-runtime-kubeconfig` — tells the operator to watch and reconcile PlatformMesh resources on a remote runtime cluster (KCP workspace). The manager's REST config points to this cluster. The PlatformMesh CR and service values Secrets live on this remote cluster.
- `--remote-infra-kubeconfig` — only needed when the operator does not run on the infra cluster (i.e., **Local** != **Infra**). Makes the operator create FluxCD/ArgoCD resources on a separate infra cluster instead of the local cluster.

### How Remote Differs from Local

| Aspect | Local (single-cluster) | Remote (multi-cluster) |
|--------|----------------------|----------------------|
| Manager REST config | In-cluster | `--remote-runtime-kubeconfig` |
| Infra client | Same as runtime | Separate `--remote-infra-kubeconfig` or in-cluster |
| HelmRelease spec | No `kubeConfig` field | Includes `spec.kubeConfig.secretRef` |
| ArgoCD Application | `destination.server: https://kubernetes.default.svc` | `destination.server: https://kubernetes.default.svc` |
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

**ArgoCD Applications** use `https://kubernetes.default.svc` as their destination server. Profile-based destination overrides are no longer supported.

**OCM Resources** are always applied to the runtime cluster (where the OCM controller runs), regardless of remote mode.

### Known Issues and Limitations

- The operator currently supports only a **single remote deployment** — one runtime cluster and one infra cluster per operator instance. To manage multiple remote environments, deploy separate operator instances.

## Subroutines

The platform-mesh-operator processes the PlatformMesh resource through several subroutines:

### Deployment

The Deployment subroutine manages the deployment of platform-mesh components:

- Reads service values Secrets and PlatformMesh overrides, applies built-in deployment metadata, then renders Go templates from `gotemplates/infra/` and `gotemplates/components/`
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
- For FluxCD: creates the chart sources (one pinned `OCIRepository` per chart version, a `GitRepository` or a `HelmRepository`). It never writes a `HelmRelease`; see [Release rollout (FluxCD)](#release-rollout-fluxcd)
- For ArgoCD: updates Application objects with resolved OCI repository URLs from OCM Resources
- For ArgoCD: manages image version extraction and stores versions in the ImageVersionStore

#### Behavior selection: `repo` / `artifact`

Each OCM `Resource` declares what it represents via a `repo` and `artifact` value (read from annotations first, falling back to labels for backwards compatibility). The combination selects which update the subroutine performs:

| `repo` | `artifact` | Behavior |
|--------|-----------|----------|
| `oci` | `chart` | Create an `OCIRepository` named `<release>-<hash of the chart>`, labelled `platform-mesh.io/chart-for: <release>` |
| `git` | `chart` | Create/update a `GitRepository` |
| `helm` | `chart` | Create/update a `HelmRepository` |
| `oci` or `helm` | `image` | Nothing for FluxCD: the DeploymentSubroutine writes the image location (see below) |

For ArgoCD, `artifact: chart` updates the Application's `targetRevision`/`repoURL`, and `artifact: image` updates the Application's Helm values instead.

#### Image localization

For `artifact: image` Resources, the image's registry/repository/tag/digest are written into the target `HelmRelease`'s Helm values (by the DeploymentSubroutine for FluxCD, by this subroutine for ArgoCD), sourced from the OCM component version's access information — never from chart defaults. This keeps air-gapped deployments pinned to the internal registry instead of falling back to a chart's public-registry default.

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
| `for` | Resource's own name; namespace from the Resource itself | Target `HelmRelease`/Application, as `name` or `namespace/name` |
| `path` | `image.tag` | Dot-path under `spec.values` where the tag is written |
| `version-path` | `status.resource.version` | Dot-path on the Resource to fall back to when no localized tag is present |
| `image-ref` | _(split)_ | Set to `combined` for charts expecting a single host-qualified `repository` instead of separate `registry`/`repository` |
| `unsuspend` | _(none)_ | Deprecated. HelmReleases are no longer suspended to wait for their images; `true` still lifts an explicit `suspend: true` once the image is resolved, with a warning |

#### Release rollout (FluxCD)

A `HelmRelease` has three inputs that change on an upgrade: the values, the chart and the image coordinates. Flux upgrades a release whenever one of them changes, so writing them one at a time let it upgrade with the values of the new platform version and the chart or image of the old one (platform-mesh#894). The DeploymentSubroutine therefore is the only writer of `HelmRelease`s and writes all three in one apply:

1. It reads the target release from the OCM `Component` (`status.component.version`, once `Ready` for its current generation). While the Component has not resolved it, the OCM `Resource`s are not re-applied and every `HelmRelease` they feed is held back; everything else is still applied.
2. It applies every OCM `Resource` first, with the target release as an additional status field: `spec.additionalStatusFields.releaseFence: "'<release>'"`. A Resource reporting `status.additional.releaseFence` equal to the target release, `Ready` for its current generation, was resolved against that release.
3. For each `HelmRelease`, it waits until the chart Resource and every image Resource feeding it (by `for`, or by name) report the target release. It then sets `chartRef` to the pinned `OCIRepository` of that chart (or `chart.spec.version` for a `HelmRepository` chart), the image coordinates and the annotation `platform-mesh.io/release: <release>`, and applies it. Until then it does not apply the `HelmRelease` at all, so the deployed release keeps its matching set. The subroutine reports `Pending` with the releases it is waiting for and requeues; the subroutines after it still run. A `HelmRelease` taking its chart from an `OCIRepository` or `HelmRepository` that no chart Resource feeds is held back too, since nothing would create or version its source. An explicit `suspend: true` is kept, unless an image Resource of the release carries the deprecated `unsuspend: "true"`, which still lifts it (with a warning).
4. Once a `HelmRelease` points at a new pinned `OCIRepository`, the ones of other chart versions, and the unpinned one of earlier operators, are deleted.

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
