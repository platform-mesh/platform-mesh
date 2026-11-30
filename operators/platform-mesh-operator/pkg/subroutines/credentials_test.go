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
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"
)

const generatedCredentialValues = `
credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true}}
`

func credentialTestVars(t *testing.T, values string) map[string]any {
	t.Helper()
	var parsed map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(values), &parsed))
	return map[string]any{
		"deploymentTechnology": "fluxcd",
		"values":               map[string]any{"services": map[string]any{"infra": map[string]any{"enabled": false, "values": parsed}}},
	}
}

func credentialTestSecret(name, username, password string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "platform-mesh-system"},
		Data:       map[string][]byte{"username": []byte(username), "password": []byte(password), "extra": []byte("retained")},
	}
}

func TestReconcileCredentials(t *testing.T) {
	tests := []struct {
		name     string
		values   string
		existing []*corev1.Secret
		created  []string
		err      string
		password string
	}{
		{name: "default off", values: `cnpg: {enabled: true}`},
		{name: "explicitly off", values: `credentials: {enabled: false}
cnpg: {enabled: true}`},
		{name: "CNPG off", values: `credentials: {enabled: true}`},
		{name: "generate independently of Helm deployment", values: generatedCredentialValues, created: []string{"cnpg-keycloak-user", "cnpg-openfga-user"}},
		{name: "explicit role passwords remain Helm owned", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {password: explicit}, openfga: {password: explicit}}}`},
		{name: "explicit DB password seeds role", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {password: explicit}}}`, created: []string{"cnpg-keycloak-user", "cnpg-openfga-user"}, password: "explicit"},
		{name: "legacy password reused", values: generatedCredentialValues, existing: []*corev1.Secret{credentialTestSecret("keycloak-db-credentials", "keycloak", "legacy")}, created: []string{"cnpg-keycloak-user", "cnpg-openfga-user"}, password: "legacy"},
		{name: "supplied role Secret", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {existingSecret: supplied}}}`, existing: []*corev1.Secret{credentialTestSecret("supplied", "keycloak", "external")}, created: []string{"cnpg-openfga-user"}},
		{name: "missing supplied role never generated", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {existingSecret: supplied}}}`, err: "must already exist"},
		{name: "supplied DB Secret reused", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {existingSecret: supplied}}}`, existing: []*corev1.Secret{credentialTestSecret("supplied", "keycloak", "external")}, created: []string{"cnpg-keycloak-user", "cnpg-openfga-user"}, password: "external"},
		{name: "explicit reference to generated name must exist", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {existingSecret: cnpg-keycloak-user}}}`, err: "must already exist"},
		{name: "external DB is not provisioned", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {host: database.example, existingSecret: external-db}}}`, created: []string{"cnpg-keycloak-user", "cnpg-openfga-user"}},
		{name: "invalid second group creates nothing", values: generatedCredentialValues, existing: []*corev1.Secret{credentialTestSecret("cnpg-openfga-user", "openfga", "")}, err: "non-empty"},
		{name: "existing username mismatch", values: generatedCredentialValues, existing: []*corev1.Secret{credentialTestSecret("cnpg-keycloak-user", "wrong", "legacy")}, err: "configured username"},
		{name: "invalid credential encoding", values: generatedCredentialValues, existing: []*corev1.Secret{credentialTestSecret("cnpg-openfga-user", "openfga", string([]byte{0xff}))}, err: "UTF-8"},
		{name: "legacy password conflict", values: generatedCredentialValues, existing: []*corev1.Secret{credentialTestSecret("keycloak-db-credentials", "keycloak", "old"), credentialTestSecret("cnpg-keycloak-user", "keycloak", "different")}, err: "passwords must match"},
		{name: "configured password conflict", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {password: first}}}
keycloak: {operator: {enabled: true, db: {password: second}}}`, err: "passwords must match"},
		{name: "configured username conflict", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {username: different, password: explicit}}}`, err: "usernames must match"},
		{name: "explicit DB Secret retains its default username", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {username: custom}}}
keycloak: {operator: {enabled: true, db: {password: explicit}}}`, err: "usernames must match"},
		{name: "role reference and password conflict", values: `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {existingSecret: supplied, password: explicit}}}`, err: "cannot combine"},
		{name: "DB reference and password conflict", values: `credentials: {enabled: true}
cnpg: {enabled: true}
keycloak: {operator: {enabled: true, db: {existingSecret: supplied, password: explicit}}}`, err: "cannot be combined"},
		{name: "invalid config does not disclose value", values: `credentials: {enabled: sensitive-value}`, err: "invalid infra credential configuration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			builder := fake.NewClientBuilder().WithScheme(scheme)
			for _, secret := range tt.existing {
				builder.WithObjects(secret.DeepCopy())
			}
			cl := builder.Build()
			r := &DeploymentSubroutine{clientRuntime: cl}
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "platform-mesh-system"}}
			err := r.reconcileCredentials(t.Context(), inst, credentialTestVars(t, tt.values))
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				require.NotContains(t, err.Error(), "sensitive-value")
			} else {
				require.NoError(t, err)
			}
			var all corev1.SecretList
			require.NoError(t, cl.List(t.Context(), &all))
			require.Len(t, all.Items, len(tt.existing)+len(tt.created))
			for _, original := range tt.existing {
				var actual corev1.Secret
				require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(original), &actual))
				require.Equal(t, original.Data, actual.Data)
			}
			for _, name := range tt.created {
				var secret corev1.Secret
				require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Namespace: inst.Namespace, Name: name}, &secret))
				require.Empty(t, secret.OwnerReferences)
				require.Empty(t, secret.Annotations)
				if name == "cnpg-keycloak-user" && tt.password != "" {
					require.Equal(t, tt.password, string(secret.Data["password"]))
				} else {
					decoded, err := hex.DecodeString(string(secret.Data["password"]))
					require.NoError(t, err)
					require.Len(t, decoded, 32)
				}
			}
			if tt.err == "" {
				require.NoError(t, r.reconcileCredentials(t.Context(), inst, credentialTestVars(t, tt.values)))
				var again corev1.SecretList
				require.NoError(t, cl.List(t.Context(), &again))
				require.Equal(t, all.Items, again.Items)
			}
		})
	}
}

func TestCredentialNamespaceAndRuntimeClient(t *testing.T) {
	for _, technology := range []string{deploymentTechFluxCD, deploymentTechArgoCD} {
		t.Run(technology, func(t *testing.T) {
			cl := fake.NewClientBuilder().Build()
			infra := fake.NewClientBuilder().Build()
			r := &DeploymentSubroutine{clientRuntime: cl, clientInfra: infra}
			vars := credentialTestVars(t, `credentials: {enabled: true}
cnpg: {enabled: true, roles: {keycloak: {username: custom}}}`)
			vars["deploymentTechnology"] = technology
			vars["values"].(map[string]any)["services"].(map[string]any)["infra"].(map[string]any)["targetNamespace"] = "custom-namespace"
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "runtime"}}
			require.NoError(t, r.reconcileCredentials(t.Context(), inst, vars))
			wantNamespace := "custom-namespace"
			if technology == deploymentTechArgoCD {
				wantNamespace = inst.Namespace
			}
			var secret corev1.Secret
			require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Namespace: wantNamespace, Name: "cnpg-keycloak-user"}, &secret))
			require.Equal(t, "custom", string(secret.Data["username"]))
			var all corev1.SecretList
			require.NoError(t, infra.List(t.Context(), &all))
			require.Empty(t, all.Items)
		})
	}
}

func TestCredentialConcurrentCreate(t *testing.T) {
	for _, matching := range []bool{true, false} {
		t.Run(fmt.Sprintf("matching=%t", matching), func(t *testing.T) {
			base := fake.NewClientBuilder().Build()
			raced := false
			cl := interceptor.NewClient(base, interceptor.Funcs{Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
				if !raced {
					raced = true
					winner := obj.(*corev1.Secret).DeepCopy()
					if !matching {
						winner.Data["password"] = []byte("concurrent")
					}
					require.NoError(t, cl.Create(ctx, winner))
					return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, obj.GetName())
				}
				return cl.Create(ctx, obj, opts...)
			}})
			r := &DeploymentSubroutine{clientRuntime: cl}
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "platform-mesh-system"}}
			vars := credentialTestVars(t, generatedCredentialValues)
			err := r.reconcileCredentials(t.Context(), inst, vars)
			if matching {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "retry reconciliation")
			}
			require.NoError(t, r.reconcileCredentials(t.Context(), inst, vars))
			var all corev1.SecretList
			require.NoError(t, base.List(t.Context(), &all))
			require.Len(t, all.Items, 2)
			require.NotEqual(t, all.Items[0].Data["password"], all.Items[1].Data["password"])
		})
	}
}

func TestCredentialAPIErrorsDoNotExposeData(t *testing.T) {
	for _, operation := range []string{"read", "create"} {
		t.Run(operation, func(t *testing.T) {
			hooks := interceptor.Funcs{}
			if operation == "read" {
				hooks.Get = func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectKey, ctrlruntimeclient.Object, ...ctrlruntimeclient.GetOption) error {
					return fmt.Errorf("sensitive-password")
				}
			} else {
				hooks.Create = func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
					return fmt.Errorf("sensitive-password")
				}
			}
			r := &DeploymentSubroutine{clientRuntime: fake.NewClientBuilder().WithInterceptorFuncs(hooks).Build()}
			inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: "platform-mesh-system"}}
			err := r.reconcileCredentials(t.Context(), inst, credentialTestVars(t, generatedCredentialValues))
			require.ErrorContains(t, err, "cannot "+operation+" credential Secret")
			require.NotContains(t, err.Error(), "sensitive-password")
		})
	}
}
