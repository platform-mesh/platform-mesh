/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	pmauthorization "go.platform-mesh.io/apis/authorization"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PlatformMeshSpec defines the desired state of PlatformMesh
type PlatformMeshSpec struct {
	Exposure       *ExposureConfig      `json:"exposure,omitempty"`
	Kcp            Kcp                  `json:"kcp,omitempty"`
	Values         apiextensionsv1.JSON `json:"values,omitempty"`
	OCM            *OCMConfig           `json:"ocm,omitempty"`
	FeatureToggles []FeatureToggle      `json:"featureToggles,omitempty"`
	InfraValues    apiextensionsv1.JSON `json:"infraValues,omitempty"`
	Wait           *WaitConfig          `json:"wait,omitempty"`

	// Services is the source of truth for component service enablement.
	// Only entries with enabled=true are selected; omitted services are disabled.
	// An absent or empty object selects no component services. Service enablement
	// flags in spec.values are ignored.
	// Available services: account-operator, authorization-controller, extension-manager-operator,
	// pm-keycloak-operator, pm-openfga-operator, provider-operator, infra, kubernetes-graphql-gateway,
	// iam-service, pm-openfga-authz-webhook, extension-manager-virtual-workspace,
	// marketplace, portal, marketplace-ui, iam-ui, openfga, kcp-operator,
	// keycloak-operator, cnpg-operator, terminal-controller-manager, observability.
	// +optional
	Services *ServicesConfiguration `json:"services,omitempty"`

	// Authentication names the identity provider kcp and the portal use instead of Keycloak.
	// +optional
	Authentication *Authentication `json:"authentication,omitempty"`

	// Authorization selects the engine that enforces Platform Mesh permissions.
	// +optional
	Authorization *Authorization `json:"authorization,omitempty"`
}

// ServiceName identifies a supported PlatformMesh component service.
type ServiceName string

const (
	AccountOperator                  ServiceName = "account-operator"
	AuthorizationController          ServiceName = "authorization-controller"
	ExtensionManagerOperator         ServiceName = "extension-manager-operator"
	PMKeycloakOperator               ServiceName = "pm-keycloak-operator"
	PMOpenFGAOperator                ServiceName = "pm-openfga-operator"
	ProviderOperator                 ServiceName = "provider-operator"
	Infra                            ServiceName = "infra"
	KubernetesGraphQLGateway         ServiceName = "kubernetes-graphql-gateway"
	IAMService                       ServiceName = "iam-service"
	PMOpenFGAAuthzWebhook            ServiceName = "pm-openfga-authz-webhook"
	ExtensionManagerVirtualWorkspace ServiceName = "extension-manager-virtual-workspace"
	Marketplace                      ServiceName = "marketplace"
	Portal                           ServiceName = "portal"
	MarketplaceUI                    ServiceName = "marketplace-ui"
	IAMUI                            ServiceName = "iam-ui"
	OpenFGA                          ServiceName = "openfga"
	KCPOperator                      ServiceName = "kcp-operator"
	KeycloakOperator                 ServiceName = "keycloak-operator"
	CNPGOperator                     ServiceName = "cnpg-operator"
	TerminalControllerManager        ServiceName = "terminal-controller-manager"
	Observability                    ServiceName = "observability"
)

// ServicesConfiguration configures the supported PlatformMesh component services.
type ServicesConfiguration struct {
	// +optional
	AccountOperator *ServiceConfiguration `json:"account-operator,omitempty"`
	// +optional
	AuthorizationController *ServiceConfiguration `json:"authorization-controller,omitempty"`
	// +optional
	ExtensionManagerOperator *ServiceConfiguration `json:"extension-manager-operator,omitempty"`
	// +optional
	PMKeycloakOperator *ServiceConfiguration `json:"pm-keycloak-operator,omitempty"`
	// +optional
	PMOpenFGAOperator *ServiceConfiguration `json:"pm-openfga-operator,omitempty"`
	// +optional
	ProviderOperator *ServiceConfiguration `json:"provider-operator,omitempty"`
	// +optional
	Infra *ServiceConfiguration `json:"infra,omitempty"`
	// +optional
	KubernetesGraphQLGateway *ServiceConfiguration `json:"kubernetes-graphql-gateway,omitempty"`
	// +optional
	IAMService *ServiceConfiguration `json:"iam-service,omitempty"`
	// +optional
	PMOpenFGAAuthzWebhook *ServiceConfiguration `json:"pm-openfga-authz-webhook,omitempty"`
	// +optional
	ExtensionManagerVirtualWorkspace *ServiceConfiguration `json:"extension-manager-virtual-workspace,omitempty"`
	// +optional
	Marketplace *ServiceConfiguration `json:"marketplace,omitempty"`
	// +optional
	Portal *ServiceConfiguration `json:"portal,omitempty"`
	// +optional
	MarketplaceUI *ServiceConfiguration `json:"marketplace-ui,omitempty"`
	// +optional
	IAMUI *ServiceConfiguration `json:"iam-ui,omitempty"`
	// +optional
	OpenFGA *ServiceConfiguration `json:"openfga,omitempty"`
	// +optional
	KCPOperator *ServiceConfiguration `json:"kcp-operator,omitempty"`
	// +optional
	KeycloakOperator *ServiceConfiguration `json:"keycloak-operator,omitempty"`
	// +optional
	CNPGOperator *ServiceConfiguration `json:"cnpg-operator,omitempty"`
	// +optional
	TerminalControllerManager *ServiceConfiguration `json:"terminal-controller-manager,omitempty"`
	// +optional
	Observability *ServiceConfiguration `json:"observability,omitempty"`
}

// ServiceConfiguration configures one supported component service.
type ServiceConfiguration struct {
	// Enabled controls whether the service should be deployed.
	// +required
	Enabled bool `json:"enabled"`
}

// Authentication configures the identity providers kcp trusts.
type Authentication struct {
	// OIDC is an external OIDC issuer.
	// +optional
	OIDC *OIDCAuthentication `json:"oidc,omitempty"`
}

// Authorization configures the authorization backend.
type Authorization struct {
	// Backend selects OpenFGA or native kcp RBAC.
	// +kubebuilder:validation:Enum=openfga;kube
	// +kubebuilder:default=openfga
	Backend pmauthorization.Backend `json:"backend,omitempty"`
}

// AuthorizationBackend returns the effective authorization backend.
func (i *PlatformMesh) AuthorizationBackend() pmauthorization.Backend {
	if i.Spec.Authorization == nil || i.Spec.Authorization.Backend == "" {
		return pmauthorization.BackendOpenFGA
	}
	return i.Spec.Authorization.Backend
}

// AuthorizationBindingsMigrated is the condition recorded after legacy role assignments
// have been verified in their bindings and the legacy writers have stopped.
const AuthorizationBindingsMigrated = "AuthorizationBindingsMigrated"

func (i *PlatformMesh) AuthorizationBindingsReady() bool {
	return meta.IsStatusConditionTrue(i.Status.Conditions, AuthorizationBindingsMigrated)
}

// OIDCAuthentication names one OIDC issuer with the flag-style settings of kube-apiserver.
type OIDCAuthentication struct {

	// TODO(ntnn): Should look into supporting the structured AuthenticationConfiguration.

	// IssuerURL is the issuer as it appears in the iss claim.
	// +kubebuilder:validation:Pattern=`^https://`
	IssuerURL string `json:"issuerURL"`
	// ClientID is the audience tokens must be issued for.
	// +kubebuilder:validation:MinLength=1
	ClientID string `json:"clientID"`
	// UsernameClaim is the claim holding the username.
	// +kubebuilder:default=email
	// +optional
	UsernameClaim string `json:"usernameClaim,omitempty"`
	// GroupsClaim is the claim holding the groups.
	// +kubebuilder:default=groups
	// +optional
	GroupsClaim string `json:"groupsClaim,omitempty"`
	// UsernamePrefix is prepended to every username.
	// +optional
	UsernamePrefix string `json:"usernamePrefix,omitempty"`
	// GroupsPrefix is prepended to every group.
	// +optional
	GroupsPrefix string `json:"groupsPrefix,omitempty"`
	// KubectlClientID is the client kubeconfigs log in with: a client of the issuer
	// that needs no secret and accepts a localhost redirect. Defaults to ClientID.
	// kcp accepts tokens issued for ClientID only.
	// +optional
	KubectlClientID string `json:"kubectlClientID,omitempty"`
	// KubectlClientSecretRef names the Secret, in the namespace of the
	// PlatformMesh resource, with the secret of KubectlClientID, for an issuer
	// whose clients cannot be public. Its value protects nothing: every
	// AccountInfo publishes it and every kubeconfig the portal hands out
	// contains it. Leave empty for a public client.
	// +optional
	KubectlClientSecretRef *SecretKeyReference `json:"kubectlClientSecretRef,omitempty"`
	// KubectlScopes are the scopes kubeconfigs request besides openid, such as
	// email or groups. Empty leaves the choice to the portal.
	// +optional
	KubectlScopes []string `json:"kubectlScopes,omitempty"`
}

// SecretKeyReference names one key of a Secret.
type SecretKeyReference struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
}

type WaitConfig struct {
	ResourceTypes []ResourceType `json:"resourceTypes,omitempty"` // e.g., apps/v1/Deployment, core/v1/
}

type ResourceType struct {
	metav1.GroupVersionKind `json:",inline"`
	Name                    string `json:"name,omitempty"`
	Namespace               string `json:"namespace,omitempty"`
	metav1.LabelSelector    `json:",inline,omitempty"`
	metav1.ConditionStatus  `json:"conditionStatus,omitempty"` // e.g., "True"
	metav1.RowConditionType `json:"conditionType,omitempty"`   // e.g., "Ready"
}
type FeatureToggle struct {
	Name       string            `json:"name,omitempty"`
	Parameters map[string]string `json:"parameters,omitempty"`
}

type OCMConfig struct {
	Repo          *RepoConfig            `json:"repo,omitempty"`
	Component     *ComponentConfig       `json:"component,omitempty"`
	ReferencePath []ReferencePathElement `json:"referencePath,omitempty"`
}

type ReferencePathElement struct {
	Name string `json:"name"`
}

type RepoConfig struct {
	// +kubebuilder:default="platform-mesh"
	Name string `json:"name,omitempty"`
}

type ComponentConfig struct {
	// +kubebuilder:default="platform-mesh"
	Name string `json:"name,omitempty"`
}

type ExposureConfig struct {
	BaseDomain string `json:"baseDomain,omitempty"`
	Port       int    `json:"port,omitempty"`
	Protocol   string `json:"protocol,omitempty"`
}

type Kcp struct {
	ProviderConnections      []ProviderConnection             `json:"providerConnections,omitempty"`
	ExtraProviderConnections []ProviderConnection             `json:"extraProviderConnections,omitempty"`
	ExtraDefaultAPIBindings  []DefaultAPIBindingConfiguration `json:"extraDefaultAPIBindings,omitempty"`
	// +optional
	ExtraWorkspaces []WorkspaceDeclaration `json:"extraWorkspaces,omitempty"`
}

type WorkspaceDeclaration struct {
	Path string                 `json:"path"`
	Type WorkspaceTypeReference `json:"type"`
}

type WorkspaceTypeReference struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type DefaultAPIBindingConfiguration struct {
	WorkspaceTypePath string `json:"workspaceTypePath"`
	Export            string `json:"export"`
	Path              string `json:"path"`
}

type InitializerConnection struct {
	WorkspaceTypeName string `json:"workspaceTypeName"`
	Path              string `json:"path"`
	Secret            string `json:"secret,omitempty"`
	Namespace         string `json:"namespace,omitempty"`
}

type WebhookConfiguration struct {
	SecretRef  SecretReference      `json:"secretRef,omitempty"`
	SecretData string               `json:"secretData,omitempty"`
	WebhookRef KCPAPIVersionKindRef `json:"webhookRef"`
}

type KCPAPIVersionKindRef struct {
	ApiVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Path       string `json:"path"`
}

type SecretReference struct {
	// +optional
	Name string `json:"name,omitempty" protobuf:"bytes,1,opt,name=name"`
	// +optional
	Namespace string `json:"namespace,omitempty" protobuf:"bytes,2,opt,name=namespace"`
}

// +kubebuilder:validation:XValidation:rule="!(has(self.readOnly) && self.readOnly && has(self.adminAuth) && self.adminAuth)",message="readOnly cannot be combined with adminAuth"
type ProviderConnection struct {
	EndpointSliceName *string `json:"endpointSliceName,omitempty"`
	// APIExportNames lists APIExport names in the workspace specified by Path.
	// Used to build RBAC for scoped kubeconfig when endpointSliceName is not set.
	// Each APIExport generates its own ClusterRole, all bound to the same ServiceAccount.
	// +optional
	// +kubebuilder:validation:items:MinLength=1
	APIExportNames []string `json:"apiExportNames,omitempty"`
	Path           string   `json:"path,omitempty"`
	RawPath        *string  `json:"rawPath,omitempty"`
	Secret         string   `json:"secret"`
	External       bool     `json:"external,omitempty"`
	Namespace      *string  `json:"namespace,omitempty"`
	// AdminAuth when true opts into cluster-admin certificate material. When false or omitted, the operator writes a scoped kubeconfig (ServiceAccount token and RBAC from the APIExports).
	// Scoped mode requires exactly one of endpointSliceName (virtual workspace server from slice) or apiExportNames (workspace server for Path).
	// +optional
	AdminAuth *bool `json:"adminAuth,omitempty"`
	// ReadOnly limits a scoped kubeconfig to get, list and watch. Not allowed together with adminAuth.
	// Permission claims are not granted in the connection's workspace; claimed resources stay readable through the virtual workspace.
	// +optional
	ReadOnly bool `json:"readOnly,omitempty"`
}

// PlatformMeshStatus defines the observed state of PlatformMesh
type PlatformMeshStatus struct {
	Authorization      *AuthorizationStatus `json:"authorization,omitempty"`
	Conditions         []metav1.Condition   `json:"conditions,omitempty"`
	ObservedGeneration int64                `json:"observedGeneration,omitempty" protobuf:"varint,3,opt,name=observedGeneration"`
	NextReconcileTime  metav1.Time          `json:"nextReconcileTime,omitempty"`
	KcpWorkspaces      []KcpWorkspace       `json:"kcpWorkspaces,omitempty"`
}

// AuthorizationStatus records the selected backend before deployment changes.
type AuthorizationStatus struct {
	Backend pmauthorization.Backend `json:"backend"`
	// Existing identifies an installation whose authorization predates bindings.
	Existing bool                        `json:"existing,omitempty"`
	Phase    AuthorizationMigrationPhase `json:"phase"`
}

// AuthorizationMigrationPhase tracks durable cutover milestones.
type AuthorizationMigrationPhase string

const (
	AuthorizationPreparing  AuthorizationMigrationPhase = "Preparing"
	AuthorizationQuiescing  AuthorizationMigrationPhase = "Quiescing"
	AuthorizationImporting  AuthorizationMigrationPhase = "Importing"
	AuthorizationActivating AuthorizationMigrationPhase = "Activating"
	AuthorizationActive     AuthorizationMigrationPhase = "Active"
)

type KcpWorkspace struct {
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='KcpsetupSubroutine')].status",name="KCP",type=string,description="KCP status (shows reason if Unknown)",priority=0
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='KcpsetupSubroutine')].reason",name="KCP_REASON",type=string,description="KCP reason if status is Unknown",priority=1
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='ProvidersecretSubroutine')].status",name="SECRET",type=string,description="Provider Secret status (shows reason if Unknown)",priority=0
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='ProvidersecretSubroutine')].reason",name="SECRET_REASON",type=string,description="Provider Secret reason if status is Unknown",priority=1
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='DeploymentSubroutine')].status",name="DEPLOYMENT",type=string,description="Deployment status (shows reason if Unknown)",priority=0
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='DeploymentSubroutine')].reason",name="DEPLOYMENT_REASON",type=string,description="Deployment reason if status is Unknown",priority=1
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='WaitSubroutine')].status",name="WAIT",type=string,description="Wait status (shows reason if Unknown)",priority=0
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='WaitSubroutine')].reason",name="WAIT_REASON",type=string,description="Wait reason if status is Unknown",priority=1
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='Ready')].status",name="Ready",type=string,description="Shows if resource is ready",priority=0

// PlatformMesh is the Schema for the platform-mesh API
type PlatformMesh struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PlatformMeshSpec   `json:"spec,omitempty"`
	Status PlatformMeshStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PlatformMeshList contains a list of PlatformMesh
type PlatformMeshList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PlatformMesh `json:"items"`
}

func (i *PlatformMesh) GetConditions() []metav1.Condition           { return i.Status.Conditions }
func (i *PlatformMesh) SetConditions(conditions []metav1.Condition) { i.Status.Conditions = conditions }
