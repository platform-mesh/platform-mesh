# infra

Infrastructure dependencies for a Platform Mesh installation (kcp, Keycloak, cert-manager, etc.). This chart is not intended to be installed directly — it is always managed by the platform-mesh-operator via its shared runtime contract and static profile settings.

![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square)
## Values
| Key | Type | Default | Description |
|-----|------|---------|-------------|
| cnpg.cluster.affinity | object | `{}` | Pod affinity of the PostgreSQL instances (CNPG Cluster spec.affinity). |
| cnpg.cluster.failoverDelay | string | `nil` | Seconds to wait before a failover after the primary fails (CNPG failoverDelay). Unset (null) keeps the CNPG default. |
| cnpg.cluster.image.digest | string | `""` | PostgreSQL image digest (when set, overrides tag) |
| cnpg.cluster.image.registry | string | `"ghcr.io"` | PostgreSQL image registry |
| cnpg.cluster.image.repository | string | `"cloudnative-pg/postgresql"` | PostgreSQL image repository (without registry) |
| cnpg.cluster.image.tag | string | `"18.6-system-trixie"` | PostgreSQL image tag |
| cnpg.cluster.instances | int | `2` | PostgreSQL instances, including a standby for failover. Tilt overrides this to one for local development. |
| cnpg.cluster.name | string | `"platform-mesh-pg"` |  |
| cnpg.cluster.postgresql.maxConnections | string | `"200"` |  |
| cnpg.cluster.postgresql.sharedBuffers | string | `"128MB"` |  |
| cnpg.cluster.smartShutdownTimeout | string | `nil` | Seconds for a smart shutdown before a fast shutdown (CNPG smartShutdownTimeout). Unset (null) keeps the CNPG default. 0 skips the smart shutdown. |
| cnpg.cluster.stopDelay | string | `nil` | Seconds to wait for an instance to stop (CNPG stopDelay). Unset (null) keeps the CNPG default. |
| cnpg.cluster.storage.size | string | `"2Gi"` |  |
| cnpg.cluster.switchoverDelay | string | `nil` | Seconds the primary has to shut down during a switchover (CNPG switchoverDelay). Unset (null) keeps the CNPG default. |
| cnpg.cluster.topologySpreadConstraints | list | `[]` | Topology spread constraints of the PostgreSQL instances. |
| cnpg.databases[0].name | string | `"keycloak"` |  |
| cnpg.databases[0].owner | string | `"keycloak"` |  |
| cnpg.databases[1].name | string | `"openfga"` |  |
| cnpg.databases[1].owner | string | `"openfga"` |  |
| cnpg.enabled | bool | `false` |  |
| cnpg.roles.keycloak.secretRef | string | `"cnpg-keycloak-user"` | Role Secret with username/password keys. platform-mesh-operator generates it if missing. |
| cnpg.roles.keycloak.username | string | `"keycloak"` | PostgreSQL username for Keycloak. Must match the Secret's username. |
| cnpg.roles.openfga.secretRef | string | `"cnpg-openfga-user"` | Role Secret with username/password keys. Also set OpenFGA's datastore.existingSecret when changing it. platform-mesh-operator generates it if missing. |
| cnpg.roles.openfga.username | string | `"openfga"` | PostgreSQL username for OpenFGA. Must match the Secret's username. |
| dex.enabled | bool | `false` | Enable Dex as a local upstream OIDC identity provider |
| dex.expiry | object | `{}` | Dex `expiry` settings (token lifetimes, refresh token rotation), rendered as given (default: Dex defaults) |
| dex.extraStaticClients | list | `[]` | Further static clients, rendered as given. A client with `public: true` needs no secret and accepts any `http://localhost` redirect, which is what kubectl logs in with (default: none) |
| dex.gatewayApi.filters | list | `[]` | list of HTTPRoute filters (default: none) |
| dex.gatewayApi.hostnames | list | `[]` | hostnames for the Dex HTTPRoute |
| dex.gatewayApi.pathPrefix | string | `"/dex"` | path prefix for the Dex HTTPRoute |
| dex.health.liveness.failureThreshold | int | `3` |  |
| dex.health.liveness.path | string | `"/dex/healthz"` |  |
| dex.health.periodSeconds | int | `10` |  |
| dex.health.readiness.initialDelaySeconds | int | `0` |  |
| dex.health.readiness.path | string | `"/dex/healthz"` |  |
| dex.health.readiness.periodSeconds | int | `10` |  |
| dex.image.digest | string | `"sha256:65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab"` | Dex image digest (when set, overrides tag: registry/repository@digest) |
| dex.image.registry | string | `"ghcr.io"` | Dex image registry |
| dex.image.repository | string | `"dexidp/dex"` | Dex image repository (without registry) |
| dex.image.tag | string | `"v2.46.1"` | Dex image tag |
| dex.issuer | string | `""` | Dex issuer URL (must match external browser-reachable URL) |
| dex.passwordConnector | string | `""` | Connector for the OAuth2 password grant, which issues tokens without a browser; `local` is the static password database (default: grant disabled) |
| dex.resources.limits.cpu | string | `"200m"` |  |
| dex.resources.limits.memory | string | `"256Mi"` |  |
| dex.resources.requests.cpu | string | `"50m"` |  |
| dex.resources.requests.memory | string | `"64Mi"` |  |
| dex.service.name | string | `"dex"` | Dex service name |
| dex.service.port | int | `5556` | Dex service port |
| dex.staticClient.id | string | `"keycloak-broker"` | OIDC client ID for Keycloak identity broker |
| dex.staticClient.name | string | `"Keycloak Broker"` | Display name for the static OIDC client |
| dex.staticClient.redirectURIs | list | `[]` | Allowed redirect URIs (Keycloak broker callback URLs) |
| dex.staticClient.secret | string | `""` | OIDC client secret for Keycloak identity broker. Required when Dex is enabled. |
| dex.staticClient.trustedPeers | list | `[]` | IDs of clients that may request tokens for this client, with the scope `audience:server:client_id:<id>`: the clients of `extraStaticClients` whose tokens the audience of this client has to accept (default: none) |
| dex.staticPasswords | list | `[]` | Optional Dex users with bcrypt password hashes. No users are provided by default. |
| exposure.baseDomain | string | `""` | Public hostname without protocol or port. Required for public resources; the platform-mesh operator supplies it from PlatformMesh.spec.exposure. |
| exposure.gateway.name | string | `"traefik-gateway"` | Name of the existing Gateway the ListenerSet of the chart attaches to. The Gateway has to allow it in `spec.allowedListeners`. Operator-owned in Platform Mesh. |
| exposure.gateway.namespace | string | `""` | Namespace of that Gateway; empty means the release namespace. Operator-owned in Platform Mesh. |
| exposure.listenerSet.name | string | `"platform-mesh"` | Name of the ListenerSet the chart creates; the routes of all Platform Mesh charts attach to it. |
| exposure.listenerSet.namespace | string | `""` | Namespace of that ListenerSet in the parentRefs of the routes; empty means the namespace of the route. |
| exposure.normalizedPort | string | `""` | URL port string derived by the platform-mesh operator from protocol and port: empty for HTTP/80 or HTTPS/443, otherwise ":<port>". |
| exposure.port | int | `443` | Public port. |
| exposure.protocol | string | `"https"` |  |
| externalSecrets.enabled | bool | `false` |  |
| gatewayApi.enabled | bool | `true` | Toggle to enable/disable Gateway API resources |
| gatewayApi.listenerPort | string | `nil` | Port of the listeners; empty derives exposure.port. Set when the gateway Service port differs from the public port (e.g. NodePort). |
| gatewayApi.listeners | list | `[{"name":"terminate","port":null,"protocol":"HTTPS","tls":{"certificateRefs":[{"group":"","kind":"Secret","name":"domain-certificate","namespace":"platform-mesh-system"}],"mode":"Terminate"}}]` | Listeners of the ListenerSet. The HTTPS listener is hostname-less so all route hostnames share one listener (needed for HTTP/2 connection reuse on Istio). |
| gatewayApi.listenersExtra | list | `[{"allowedRoutes":{"namespaces":{"from":"All"}},"hostname":"","name":"terminate-services","port":null,"protocol":"HTTPS","tls":{"certificateRefs":[{"group":"","kind":"Secret","name":"domain-certificate","namespace":"platform-mesh-system"}],"mode":"Terminate"}}]` | Additional listeners to be added to the ListenerSet (e.g. for HTTPBin) |
| gatewayApi.listenersExtra[0].hostname | string | `""` | Empty derives *.services.<exposure.baseDomain> for the terminate-services listener |
| gatewayApi.passthrough.allowedRoutes | object | `{"namespaces":{"from":"All"}}` | allowedRoutes of the generated passthrough listeners |
| gatewayApi.passthrough.enabled | bool | `true` | Generate one TLS passthrough listener per kcp hostname (front proxy, root shard, shards). Disable to manage passthrough listeners yourself in listenersExtra; kcp TLSRoutes then attach to a listener named "passthrough". |
| gatewayApi.passthrough.port | string | `nil` | Port of the generated passthrough listeners; empty uses the shared listenerPort or exposure.port |
| hostAliases.enabled | bool | `false` |  |
| kcp.audit.enabled | bool | `false` | Enable kcp audit logging on the RootShard and all Shards. Requires at least one backend (log or webhook). Shards can override enabled, log and webhook via kcp.shards[].spec.audit. |
| kcp.audit.log.enabled | bool | `false` | Write audit events to the shard container's stdout. Events share stdout with kcp's own logs; collectors can select them as JSON lines with "kind":"Event". |
| kcp.audit.log.format | string | `"json"` | Audit log format, json or legacy |
| kcp.audit.policy.existingConfigMap | object | `{}` | Existing ConfigMap holding the audit policy, e.g. {name: my-policy, key: policy.yaml}. Takes precedence over inline. Shards are not restarted when it changes; restart them manually. |
| kcp.audit.policy.inline | object | `{}` | Full audit.k8s.io/v1 Policy replacing the built-in default (a copy of kcp's test-server audit policy, see files/kcp-audit-policy.yaml) |
| kcp.audit.webhook.configSecretName | string | `""` | Name of a Secret with a kubeconfig describing the audit webhook collector. Required when webhook.enabled is true. Any other kcp-operator AuditWebhookSpec field (mode, batchMaxWait, truncateEnabled, ...) set here is passed through as-is. |
| kcp.audit.webhook.enabled | bool | `false` | Send audit events to a webhook collector |
| kcp.auth.adminCert.enabled | bool | `true` |  |
| kcp.auth.adminCert.privateKey.algorithm | string | `"RSA"` |  |
| kcp.auth.adminCert.privateKey.size | int | `2048` |  |
| kcp.auth.adminCert.subject.organizations[0] | string | `"system:kcp:admin"` |  |
| kcp.auth.oidc.caFileRef.key | string | `"tls.crt"` |  |
| kcp.auth.oidc.caFileRef.name | string | `"domain-certificate-ca"` |  |
| kcp.auth.oidc.clientID | string | `""` |  |
| kcp.auth.oidc.enabled | bool | `false` |  |
| kcp.auth.oidc.groupsClaim | string | `"groups"` |  |
| kcp.auth.oidc.groupsPrefix | string | `""` |  |
| kcp.auth.oidc.issuerUrl | string | `""` |  |
| kcp.auth.oidc.usernameClaim | string | `"email"` |  |
| kcp.auth.oidc.usernamePrefix | string | `""` |  |
| kcp.auth.serviceAccount.enabled | bool | `true` |  |
| kcp.cacheServer.affinity | object | `{}` | Affinity of the cache server pods. |
| kcp.cacheServer.etcd.name | string | `"etcd-cache"` |  |
| kcp.cacheServer.etcd.service.name | string | `"etcd-cache-client"` |  |
| kcp.cacheServer.etcd.service.port | int | `2379` |  |
| kcp.cacheServer.name | string | `"cache-server"` |  |
| kcp.cacheServer.replicas | string | `""` |  |
| kcp.cacheServer.resources | object | `{}` |  |
| kcp.cacheServer.topologySpreadConstraints | list | `[]` | Topology spread constraints of the cache server pods. |
| kcp.certificates.caSecretRef | object | `{}` | Existing CA to sign from directly. Secret must be of type kubernetes.io/tls and contain the CA certificate and its private key. Mutually exclusive with issuerRef. |
| kcp.certificates.issuerRef | object | `{}` | Existing Issuer/ClusterIssuer that signs the kcp certificate chain. It must be able to issue CA certificates. Mutually exclusive with caSecretRef. |
| kcp.etcd.backup.compression.enabled | bool | `false` |  |
| kcp.etcd.backup.compression.policy | string | `"gzip"` |  |
| kcp.etcd.backup.deltaSnapshotMemoryLimit | string | `"1Gi"` |  |
| kcp.etcd.backup.deltaSnapshotPeriod | string | `"300s"` |  |
| kcp.etcd.backup.fullSnapshotSchedule | string | `"0 */24 * * *"` |  |
| kcp.etcd.backup.garbageCollectionPeriod | string | `"43200s"` |  |
| kcp.etcd.backup.garbageCollectionPolicy | string | `"Exponential"` |  |
| kcp.etcd.backup.image.repository | string | `"europe-docker.pkg.dev/gardener-project/public/gardener/etcdbrctl"` |  |
| kcp.etcd.backup.image.tag | string | `"v0.45.3"` |  |
| kcp.etcd.backup.leaderElection.etcdConnectionTimeout | string | `"5s"` |  |
| kcp.etcd.backup.leaderElection.reelectionPeriod | string | `"5s"` |  |
| kcp.etcd.backup.port | int | `8080` |  |
| kcp.etcd.backup.resources.limits.cpu | string | `"200m"` |  |
| kcp.etcd.backup.resources.limits.memory | string | `"1Gi"` |  |
| kcp.etcd.backup.resources.requests.cpu | string | `"23m"` |  |
| kcp.etcd.backup.resources.requests.memory | string | `"128Mi"` |  |
| kcp.etcd.defragmentationSchedule | string | `"0 */24 * * *"` |  |
| kcp.etcd.image.repository | string | `"europe-docker.pkg.dev/gardener-project/public/gardener/etcd-wrapper"` |  |
| kcp.etcd.image.tag | string | `"v0.8.4"` |  |
| kcp.etcd.name | string | `"etcd-kcp"` |  |
| kcp.etcd.quota | string | `"8Gi"` |  |
| kcp.etcd.replicas | int | `1` |  |
| kcp.etcd.resources.limits.cpu | string | `"500m"` |  |
| kcp.etcd.resources.limits.memory | string | `"1Gi"` |  |
| kcp.etcd.resources.requests.cpu | string | `"100m"` |  |
| kcp.etcd.resources.requests.memory | string | `"200Mi"` |  |
| kcp.etcd.schedulingConstraints | object | `{}` | Placement of the etcd members, passed to the Etcd spec.schedulingConstraints (affinity, topologySpreadConstraints). For example spread three members over three zones. |
| kcp.etcd.serverPort | int | `2380` |  |
| kcp.etcd.service.name | string | `"etcd-kcp-client"` |  |
| kcp.etcd.service.port | int | `2379` |  |
| kcp.etcd.sharedConfig.autoCompactionMode | string | `"periodic"` |  |
| kcp.etcd.sharedConfig.autoCompactionRetention | string | `"30m"` |  |
| kcp.etcd.storageCapacity | string | `""` | Size of the etcd volumes, for example 16Gi. Empty uses the etcd-druid default. |
| kcp.etcd.storageClass | string | `""` | Storage class of the etcd volumes. Empty uses the cluster default. |
| kcp.external.port | string | `nil` | External port override; when unset, uses exposure.port. |
| kcp.frontProxy.additionalPathMappings[0].backend | string | `"https://extension-manager-virtual-workspace.platform-mesh-system:8443"` |  |
| kcp.frontProxy.additionalPathMappings[0].backend_server_ca | string | `"/etc/kcp/tls/ca/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[0].path | string | `"/services/contentconfigurations"` |  |
| kcp.frontProxy.additionalPathMappings[0].proxy_client_cert | string | `"/etc/kcp-front-proxy/requestheader-client/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[0].proxy_client_key | string | `"/etc/kcp-front-proxy/requestheader-client/tls.key"` |  |
| kcp.frontProxy.additionalPathMappings[1].backend | string | `"https://marketplace.platform-mesh-system:8443"` |  |
| kcp.frontProxy.additionalPathMappings[1].backend_server_ca | string | `"/etc/kcp/tls/ca/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[1].path | string | `"/services/marketplace"` |  |
| kcp.frontProxy.additionalPathMappings[1].proxy_client_cert | string | `"/etc/kcp-front-proxy/requestheader-client/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[1].proxy_client_key | string | `"/etc/kcp-front-proxy/requestheader-client/tls.key"` |  |
| kcp.frontProxy.additionalPathMappings[2].backend | string | `"https://access-virtual-workspace.platform-mesh-system.svc.cluster.local:6443"` |  |
| kcp.frontProxy.additionalPathMappings[2].backend_server_ca | string | `"/etc/kcp/tls/ca/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[2].path | string | `"/services/access/clusters/{cluster}"` |  |
| kcp.frontProxy.additionalPathMappings[2].proxy_client_cert | string | `"/etc/kcp-front-proxy/requestheader-client/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[2].proxy_client_key | string | `"/etc/kcp-front-proxy/requestheader-client/tls.key"` |  |
| kcp.frontProxy.additionalPathMappings[3].backend | string | `"https://access-virtual-workspace.platform-mesh-system.svc.cluster.local:6443"` |  |
| kcp.frontProxy.additionalPathMappings[3].backend_server_ca | string | `"/etc/kcp/tls/ca/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[3].path | string | `"/services/access"` |  |
| kcp.frontProxy.additionalPathMappings[3].proxy_client_cert | string | `"/etc/kcp-front-proxy/requestheader-client/tls.crt"` |  |
| kcp.frontProxy.additionalPathMappings[3].proxy_client_key | string | `"/etc/kcp-front-proxy/requestheader-client/tls.key"` |  |
| kcp.frontProxy.affinity | object | `{}` | Affinity of the front proxy pods. |
| kcp.frontProxy.clusterIP | string | `""` |  |
| kcp.frontProxy.extraArgs[0] | string | `"--feature-gates=WorkspaceAuthentication=true"` |  |
| kcp.frontProxy.name | string | `"frontproxy"` |  |
| kcp.frontProxy.replicas | int | `1` |  |
| kcp.frontProxy.resources | object | `{}` | Optional resource requests and limits for the front proxy |
| kcp.frontProxy.topologySpreadConstraints | list | `[]` | Topology spread constraints of the front proxy pods. |
| kcp.image.repository | string | `"ghcr.io/kcp-dev/kcp"` |  |
| kcp.image.tag | string | `"v0.34.1"` |  |
| kcp.namespace | string | `"platform-mesh-system"` |  |
| kcp.proxy.replicas | string | `""` |  |
| kcp.rootShard.affinity | object | `{}` | Affinity of the root shard pods. Shards without their own spec.affinity use it too. |
| kcp.rootShard.extraArgs[0] | string | `"--feature-gates=WorkspaceAuthentication=true,CacheAPIs=true"` |  |
| kcp.rootShard.hostname | string | `""` | Hostname for the root shard. Empty uses root.kcp.<exposure.baseDomain>. |
| kcp.rootShard.replicas | int | `1` |  |
| kcp.rootShard.resources | object | `{}` | Optional resource requests and limits for the root shard |
| kcp.rootShard.shardBaseURL | string | `""` | Base URL the root shard advertises. Empty uses the HTTPS root-shard URL, omitting port 443. Explicit values override it. |
| kcp.rootShard.topologySpreadConstraints | list | `[]` | Topology spread constraints of the root shard pods. Shards without their own spec.topologySpreadConstraints use them too. |
| kcp.shards[0].name | string | `"nereus"` |  |
| kcp.shards[1].name | string | `"triton"` |  |
| kcp.webhook.authorizationWebhookSecretName | string | `"kcp-webhook-secret"` |  |
| kcp.webhook.enabled | bool | `true` |  |
| kcp.webhook.port | int | `9443` |  |
| kcp.webhook.version | string | `"v1"` |  |
| keycloak.gatewayApi.filters | list | `[]` | list of HTTPRoute filters (default: none) |
| keycloak.gatewayApi.hostnames | list | `[]` | hostnames for the Keycloak HTTPRoute |
| keycloak.gatewayApi.pathPrefix | string | `"/keycloak"` | path prefix for the Keycloak HTTPRoute |
| keycloak.operator.admin.secretRef | string | `"keycloak-admin"` | Bootstrap admin Secret with username/password/secret keys. platform-mesh-operator generates it if missing; Keycloak reads it on first start only. |
| keycloak.operator.admin.username | string | `"keycloak-admin"` | Bootstrap admin username written into the Secret generated by platform-mesh-operator |
| keycloak.operator.caSecret | string | `"domain-certificate"` | Secret with PEM CA for outbound HTTPS trust (e.g. local mkcert CA) |
| keycloak.operator.db.database | string | `"keycloak"` | Database name |
| keycloak.operator.db.host | string | `"platform-mesh-pg-rw.platform-mesh-system.svc.cluster.local"` | PostgreSQL host |
| keycloak.operator.db.port | int | `5432` | PostgreSQL port |
| keycloak.operator.db.secretRef | string | `"cnpg-keycloak-user"` | Database Secret with username/password keys. Defaults to the CNPG Keycloak role Secret; set both references when changing it. |
| keycloak.operator.enabled | bool | `false` | Enable the Keycloak CR |
| keycloak.operator.health.liveness.failureThreshold | int | `3` |  |
| keycloak.operator.health.liveness.path | string | `"/keycloak/health/live"` |  |
| keycloak.operator.health.periodSeconds | int | `10` |  |
| keycloak.operator.health.port | int | `9000` |  |
| keycloak.operator.health.readiness.initialDelaySeconds | int | `0` |  |
| keycloak.operator.health.readiness.path | string | `"/keycloak/health/ready"` |  |
| keycloak.operator.health.readiness.periodSeconds | int | `10` |  |
| keycloak.operator.health.startup.failureThreshold | int | `600` |  |
| keycloak.operator.health.startup.path | string | `"/keycloak/health"` |  |
| keycloak.operator.hostname | string | `""` | Explicit public Keycloak URL (Keycloak CR hostname.hostname). Empty derives the exposure URL plus /keycloak. Include /keycloak in a full URL to match the serving path and OIDC issuer. |
| keycloak.operator.httpEnabled | bool | `true` | Enable plain HTTP on the Keycloak pod. Keycloak sits behind gatewayAPI, which handles TLS termination. |
| keycloak.operator.image.digest | string | `""` | Keycloak image digest (when set, overrides tag: registry/repository@digest) |
| keycloak.operator.image.registry | string | `"ghcr.io"` | Keycloak image registry |
| keycloak.operator.image.repository | string | `"platform-mesh/custom-images/keycloak"` | Keycloak image repository (without registry) |
| keycloak.operator.image.tag | string | `"v26.8.1"` | Keycloak image tag (defaults to appVersion) |
| keycloak.operator.instances | int | `1` | Number of Keycloak instances |
| keycloak.operator.resources | object | `{}` | Optional Keycloak server resources, applied through the supported spec.resources field. Leave empty to use the Keycloak operator's defaults. |
| keycloak.operator.scheduling | object | `{}` | Placement of the Keycloak pods, passed to the Keycloak spec.scheduling (affinity, topologySpreadConstraints, tolerations, priorityClassName). |
| keycloak.operator.waitForDb.image.digest | string | `""` | wait-for-db init container image digest (when set, overrides tag) |
| keycloak.operator.waitForDb.image.registry | string | `"docker.io"` | wait-for-db init container image registry |
| keycloak.operator.waitForDb.image.repository | string | `"library/busybox"` | wait-for-db init container image repository (without registry) |
| keycloak.operator.waitForDb.image.tag | string | `"1.38"` | wait-for-db init container image tag |
| keycloak.service | object | `{"name":"keycloak-service","port":8080}` | service configuration |
| keycloak.service.name | string | `"keycloak-service"` | service name |
| keycloak.service.port | int | `8080` | service port |
| openfga.rbac.writePrincipals[0] | string | `"cluster.local/ns/platform-mesh-system/sa/iam-service"` |  |
| openfga.rbac.writePrincipals[1] | string | `"cluster.local/ns/platform-mesh-system/sa/pm-openfga-operator"` |  |
| openfga.rbac.writePrincipals[2] | string | `"cluster.local/ns/platform-mesh-system/sa/account-operator"` |  |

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
