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

package subroutines

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"
)

const generatedCredentialValues = `
cnpg: {enabled: true}
keycloak: {operator: {enabled: true}}
`

func credentialTestVars(t *testing.T, values string) map[string]any {
	t.Helper()
	if values == "" {
		return map[string]any{"values": map[string]any{"services": map[string]any{}}}
	}
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(values), &parsed))
	return map[string]any{
		"deploymentTechnology": deploymentTechFluxCD,
		"values": map[string]any{"services": map[string]any{
			"infra": map[string]any{"enabled": true, "values": parsed},
		}},
	}
}

func credentialTestContext(t *testing.T) context.Context {
	t.Helper()
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	return context.WithValue(t.Context(), keys.LoggerCtxKey, log)
}

func credentialTestSecret(name string, kept bool) *corev1.Secret {
	annotations := map[string]string{"other": "retained"}
	if kept {
		annotations[helmResourcePolicyAnnotation] = helmResourcePolicyKeep
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "platform-mesh-system", Annotations: annotations},
		Data:       map[string][]byte{"username": []byte("provided"), "password": []byte("provided"), "extra": []byte("retained")},
	}
}

func TestEnsureInfraCredentials(t *testing.T) {
	defaults := map[string]string{"cnpg-keycloak-user": "keycloak", "cnpg-openfga-user": "openfga", "keycloak-admin": "keycloak-admin"}
	tests := []struct {
		name     string
		values   string
		tilt     bool
		want     map[string]string
		existing []*corev1.Secret
	}{
		{name: "missing infra service"},
		{name: "missing component flags", values: `{}`},
		{name: "disabled components", values: `cnpg: {enabled: false}
keycloak: {operator: {enabled: false}}`},
		{name: "CNPG only", values: `cnpg: {enabled: true}`, want: map[string]string{"cnpg-keycloak-user": "keycloak", "cnpg-openfga-user": "openfga"}},
		{name: "Keycloak only", values: `keycloak: {operator: {enabled: true}}`, want: map[string]string{"keycloak-admin": "keycloak-admin"}},
		{name: "default references", values: generatedCredentialValues, want: defaults},
		{name: "Tilt owns infra deployment", values: generatedCredentialValues, tilt: true, want: defaults},
		{name: "custom references and usernames", values: `cnpg:
  enabled: true
  roles:
    keycloak: {secretRef: custom-db, username: database-user}
    openfga: {secretRef: custom-fga, username: fga-user}
keycloak: {operator: {enabled: true, admin: {secretRef: custom-admin, username: root}}}`, want: map[string]string{"custom-db": "database-user", "custom-fga": "fga-user", "custom-admin": "root"}},
		{name: "adopt existing data", values: generatedCredentialValues, want: defaults, existing: []*corev1.Secret{credentialTestSecret("cnpg-keycloak-user", false), credentialTestSecret("keycloak-admin", false)}},
		{name: "preserve already kept data", values: generatedCredentialValues, want: defaults, existing: []*corev1.Secret{credentialTestSecret("keycloak-admin", true)}},
		{name: "preserve supplied custom reference", values: `keycloak: {operator: {enabled: true, admin: {secretRef: supplied}}}`, want: map[string]string{"supplied": "keycloak-admin"}, existing: []*corev1.Secret{credentialTestSecret("supplied", false)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme)
			originals := map[string]*corev1.Secret{}
			for _, secret := range tt.existing {
				builder.WithObjects(secret.DeepCopy())
				originals[secret.Name] = secret
			}
			cl := builder.Build()
			r := &DeploymentSubroutine{clientRuntime: cl}
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "platform-mesh-system"}}
			vars := credentialTestVars(t, tt.values)
			if tt.tilt {
				vars["values"].(map[string]any)["services"].(map[string]any)["infra"].(map[string]any)["enabled"] = false
			}
			ctx := credentialTestContext(t)
			require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
			var all corev1.SecretList
			require.NoError(t, cl.List(ctx, &all))
			require.Len(t, all.Items, len(tt.want))
			randomValues := map[string]bool{}
			for _, secret := range all.Items {
				username, found := tt.want[secret.Name]
				require.True(t, found)
				require.Equal(t, helmResourcePolicyKeep, secret.Annotations[helmResourcePolicyAnnotation])
				require.Equal(t, "Prune=false", secret.Annotations[argoSyncOptionsAnnotation])
				if original := originals[secret.Name]; original != nil {
					require.Equal(t, original.Data, secret.Data)
					require.Equal(t, "retained", secret.Annotations["other"])
					continue
				}
				require.Equal(t, username, string(secret.Data["username"]))
				require.Equal(t, corev1.SecretTypeOpaque, secret.Type)
				require.Empty(t, secret.OwnerReferences)
				for key, value := range secret.Data {
					if key == "username" {
						continue
					}
					decoded, err := hex.DecodeString(string(value))
					require.NoError(t, err)
					require.Len(t, decoded, 32)
					require.False(t, randomValues[string(value)], "credentials must be generated independently")
					randomValues[string(value)] = true
				}
				require.NotEmpty(t, secret.Data["password"])
				if secret.Name == "keycloak-admin" || secret.Name == "custom-admin" {
					require.NotEmpty(t, secret.Data["secret"])
				}
			}
			require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
			var again corev1.SecretList
			require.NoError(t, cl.List(ctx, &again))
			require.Equal(t, all.Items, again.Items)
		})
	}
}

func TestCredentialAdoptionPreventsArgoPruning(t *testing.T) {
	for _, tt := range []struct{ options, want string }{
		{"", "Prune=false"},
		{"Prune=false", "Prune=false"},
		{"ServerSideApply=true", "ServerSideApply=true,Prune=false"},
		{"Prune=true, Delete=false,ServerSideApply=true", "Delete=false,ServerSideApply=true,Prune=false"},
	} {
		t.Run(tt.options, func(t *testing.T) {
			original := credentialTestSecret("keycloak-admin", true)
			original.Annotations[argoSyncOptionsAnnotation] = tt.options
			cl := fake.NewClientBuilder().WithObjects(original.DeepCopy()).Build()
			r := &DeploymentSubroutine{clientRuntime: cl}
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: original.Namespace}}
			vars := credentialTestVars(t, `keycloak: {operator: {enabled: true}}`)
			ctx := credentialTestContext(t)
			require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
			var secret corev1.Secret
			require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(original), &secret))
			require.Equal(t, tt.want, secret.Annotations[argoSyncOptionsAnnotation])
			require.Equal(t, helmResourcePolicyKeep, secret.Annotations[helmResourcePolicyAnnotation])
			require.Equal(t, "retained", secret.Annotations["other"])
			require.Equal(t, original.Data, secret.Data)
			require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
			var again corev1.Secret
			require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(original), &again))
			require.Equal(t, secret, again)
		})
	}
}

func TestCredentialNamespaceAndRuntimeClient(t *testing.T) {
	for _, tt := range []struct{ technology, target, want string }{
		{deploymentTechFluxCD, "target", "target"},
		{deploymentTechFluxCD, "", "runtime"},
		{deploymentTechArgoCD, "target", "runtime"},
	} {
		t.Run(tt.technology+"/"+tt.target, func(t *testing.T) {
			cl := fake.NewClientBuilder().Build()
			infra := fake.NewClientBuilder().Build()
			r := &DeploymentSubroutine{clientRuntime: cl, clientInfra: infra}
			vars := credentialTestVars(t, generatedCredentialValues)
			vars["deploymentTechnology"] = tt.technology
			vars["values"].(map[string]any)["services"].(map[string]any)["infra"].(map[string]any)["targetNamespace"] = tt.target
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "runtime"}}
			ctx := credentialTestContext(t)
			require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
			var all corev1.SecretList
			require.NoError(t, cl.List(ctx, &all))
			require.Len(t, all.Items, 3)
			for _, secret := range all.Items {
				require.Equal(t, tt.want, secret.Namespace)
			}
			require.NoError(t, infra.List(ctx, &all))
			require.Empty(t, all.Items)
		})
	}
}

func TestEnsureInfraCredentialsWithArgoSyncWave(t *testing.T) {
	cl := fake.NewClientBuilder().Build()
	r := &DeploymentSubroutine{clientRuntime: cl}
	inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "runtime"}}
	vars := credentialTestVars(t, generatedCredentialValues)
	vars["deploymentTechnology"] = deploymentTechArgoCD
	infra := vars["values"].(map[string]any)["services"].(map[string]any)["infra"].(map[string]any)
	// calculateSyncWaves adds a Go int. Copying the entire service map used to
	// panic on this field, which credential generation does not need to read.
	infra["syncWave"] = 2
	ctx := credentialTestContext(t)
	require.NoError(t, r.ensureInfraCredentials(ctx, inst, vars))
	var secrets corev1.SecretList
	require.NoError(t, cl.List(ctx, &secrets))
	require.Len(t, secrets.Items, 3)
}

func TestCredentialErrors(t *testing.T) {
	for _, operation := range []string{"read", "create", "preserve", "invalid service", "invalid values"} {
		t.Run(operation, func(t *testing.T) {
			hooks := interceptor.Funcs{}
			failure := errors.New("private-password")
			builder := fake.NewClientBuilder()
			want := "cannot " + operation + " credential Secret"
			switch operation {
			case "read":
				hooks.Get = func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectKey, ctrlruntimeclient.Object, ...ctrlruntimeclient.GetOption) error {
					return failure
				}
			case "create":
				hooks.Create = func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
					return failure
				}
			case "preserve":
				builder.WithObjects(credentialTestSecret("keycloak-admin", false))
				hooks.Patch = func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ctrlruntimeclient.Patch, ...ctrlruntimeclient.PatchOption) error {
					return failure
				}
			default:
				want = "invalid infra credential configuration"
			}
			cl := builder.WithInterceptorFuncs(hooks).Build()
			r := &DeploymentSubroutine{clientRuntime: cl}
			vars := credentialTestVars(t, `keycloak: {operator: {enabled: true}}`)
			services := vars["values"].(map[string]any)["services"].(map[string]any)
			switch operation {
			case "invalid service":
				services["infra"] = "private-password"
			case "invalid values":
				services["infra"].(map[string]any)["values"] = "private-password"
			}
			ctx := credentialTestContext(t)
			err := r.ensureInfraCredentials(ctx, &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "platform-mesh-system"}}, vars)
			require.ErrorContains(t, err, want)
			require.NotContains(t, err.Error(), "private-password")
			var all corev1.SecretList
			require.NoError(t, cl.List(ctx, &all))
			if operation == "preserve" {
				require.Len(t, all.Items, 1)
				require.Equal(t, credentialTestSecret("keycloak-admin", false).Data, all.Items[0].Data)
				require.NotContains(t, all.Items[0].Annotations, helmResourcePolicyAnnotation)
			} else {
				require.Empty(t, all.Items)
			}
		})
	}
}
