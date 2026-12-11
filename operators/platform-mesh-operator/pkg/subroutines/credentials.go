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
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	helmResourcePolicyAnnotation = "helm.sh/resource-policy"
	helmResourcePolicyKeep       = "keep"
	argoSyncOptionsAnnotation    = "argocd.argoproj.io/sync-options"
	generatedPasswordBytes       = 32
)

type infraCredential struct {
	name string
	// Empty values are filled with independently generated passwords.
	data map[string]string
}

// ensureInfraCredentials creates missing referenced Secrets before deploying infra.
// Existing data is preserved; annotations protect it from Helm deletion and Argo pruning.
func (r *DeploymentSubroutine) ensureInfraCredentials(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, tmplVars map[string]any) error {
	values, found, err := unstructured.NestedMap(tmplVars, "values", "services", "infra", "values")
	if err != nil {
		return fmt.Errorf("invalid infra credential configuration")
	}
	if !found {
		return nil
	}
	// Tilt deploys the chart itself, so component flags control generation.
	namespace := inst.Namespace
	if tmplVars["deploymentTechnology"] != deploymentTechArgoCD {
		namespace = nestedString(tmplVars, namespace, "values", "services", "infra", "targetNamespace")
	}
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())
	for _, cred := range infraCredentials(values) {
		if err := r.ensureCredential(ctx, namespace, cred, log); err != nil {
			return err
		}
	}
	return nil
}

func infraCredentials(values map[string]any) []infraCredential {
	var creds []infraCredential
	if enabled, _, _ := unstructured.NestedBool(values, "cnpg", "enabled"); enabled {
		for _, role := range []struct{ role, defaultSecret, defaultUser string }{
			{"keycloak", "cnpg-keycloak-user", "keycloak"},
			{"openfga", "cnpg-openfga-user", "openfga"},
		} {
			creds = append(creds, infraCredential{
				name: nestedString(values, role.defaultSecret, "cnpg", "roles", role.role, "secretRef"),
				data: map[string]string{
					"username": nestedString(values, role.defaultUser, "cnpg", "roles", role.role, "username"),
					"password": "",
				},
			})
		}
	}
	if enabled, _, _ := unstructured.NestedBool(values, "keycloak", "operator", "enabled"); enabled {
		creds = append(creds, infraCredential{
			name: nestedString(values, "keycloak-admin", "keycloak", "operator", "admin", "secretRef"),
			data: map[string]string{
				"username": nestedString(values, "keycloak-admin", "keycloak", "operator", "admin", "username"),
				"password": "",
				"secret":   "",
			},
		})
	}
	return creds
}

func (r *DeploymentSubroutine) ensureCredential(ctx context.Context, namespace string, cred infraCredential, log *logger.Logger) error {
	secret := &corev1.Secret{}
	err := r.clientRuntime.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cred.name}, secret)
	switch {
	case err == nil:
		options := []string{}
		for _, option := range strings.Split(secret.Annotations[argoSyncOptionsAnnotation], ",") {
			option = strings.TrimSpace(option)
			if option != "" && !strings.HasPrefix(option, "Prune=") {
				options = append(options, option)
			}
		}
		syncOptions := strings.Join(append(options, "Prune=false"), ",")
		if secret.Annotations[helmResourcePolicyAnnotation] == helmResourcePolicyKeep && secret.Annotations[argoSyncOptionsAnnotation] == syncOptions {
			if owner := ownership.OwnerFromContext(ctx); owner != nil && secret.Labels[operatorCreatedLabel] == "true" {
				if secret.Labels[ownership.UIDLabel] != string(owner.UID) {
					if err := r.clientRuntime.Patch(ctx, secret, ctrlruntimeclient.MergeFrom(secret.DeepCopy())); err != nil {
						return fmt.Errorf("cannot attribute credential Secret %s/%s (%s)", namespace, cred.name, apierrors.ReasonForError(err))
					}
				} else {
					return ownership.Record(ctx, r.clientRuntime, owner, ownership.Entry{Target: "runtime", APIVersion: "v1", Kind: "Secret", Namespace: secret.Namespace, Name: secret.Name, UID: secret.UID})
				}
			}
			return nil
		}
		patch := ctrlruntimeclient.MergeFrom(secret.DeepCopy())
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[helmResourcePolicyAnnotation] = helmResourcePolicyKeep
		secret.Annotations[argoSyncOptionsAnnotation] = syncOptions
		if err := r.clientRuntime.Patch(ctx, secret, patch); err != nil {
			return fmt.Errorf("cannot preserve credential Secret %s/%s (%s)", namespace, cred.name, apierrors.ReasonForError(err))
		}
		log.Info().Str("namespace", namespace).Str("secret", cred.name).Msg("Preserved existing credential Secret")
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("cannot read credential Secret %s/%s (%s)", namespace, cred.name, apierrors.ReasonForError(err))
	}

	data := make(map[string][]byte, len(cred.data))
	for key, value := range cred.data {
		if value == "" {
			value, err = randomPassword()
			if err != nil {
				return err
			}
		}
		data[key] = []byte(value)
	}
	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        cred.name,
			Namespace:   namespace,
			Labels:      map[string]string{"core.platform-mesh.io/operator-created": "true"},
			Annotations: map[string]string{helmResourcePolicyAnnotation: helmResourcePolicyKeep, argoSyncOptionsAnnotation: "Prune=false"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	if err := r.clientRuntime.Create(ctx, secret); err != nil {
		return fmt.Errorf("cannot create credential Secret %s/%s (%s)", namespace, cred.name, apierrors.ReasonForError(err))
	}
	log.Info().Str("namespace", namespace).Str("secret", cred.name).Msg("Generated credential Secret")
	return nil
}

func randomPassword() (string, error) {
	b := make([]byte, generatedPasswordBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("cannot generate credentials")
	}
	return hex.EncodeToString(b), nil
}

func nestedString(obj map[string]any, fallback string, fields ...string) string {
	if value, found, err := unstructured.NestedString(obj, fields...); err == nil && found && value != "" {
		return value
	}
	return fallback
}
