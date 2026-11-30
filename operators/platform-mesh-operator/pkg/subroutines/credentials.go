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
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

type databaseRoleCredentials struct {
	Username       string `json:"username"`
	Password       string `json:"password"`
	ExistingSecret string `json:"existingSecret"`
}

// Only values needed for credential provisioning are decoded here. Helm remains
// responsible for explicit password overrides and Keycloak's native admin Secret.
type infraCredentialValues struct {
	TargetNamespace string `json:"targetNamespace"`
	Values          struct {
		Credentials struct {
			Enabled bool `json:"enabled"`
		} `json:"credentials"`
		CNPG struct {
			Enabled bool `json:"enabled"`
			Cluster struct {
				Name string `json:"name"`
			} `json:"cluster"`
			Roles struct {
				Keycloak databaseRoleCredentials `json:"keycloak"`
				OpenFGA  databaseRoleCredentials `json:"openfga"`
			} `json:"roles"`
		} `json:"cnpg"`
		Keycloak struct {
			Operator struct {
				Enabled bool `json:"enabled"`
				DB      struct {
					databaseRoleCredentials
					Host string `json:"host"`
				} `json:"db"`
			} `json:"operator"`
		} `json:"keycloak"`
	} `json:"values"`
}

type credentialSource struct {
	name, username, password string
	required, readOnly       bool
}

func (r *DeploymentSubroutine) reconcileCredentials(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars map[string]any) error {
	infra, found, err := unstructured.NestedMap(templateVars, "values", "services", "infra")
	if err != nil {
		return fmt.Errorf("invalid infra credential configuration")
	}
	if !found {
		return nil
	}
	var cfg infraCredentialValues
	cfg.Values.CNPG.Cluster.Name = "platform-mesh-pg"
	cfg.Values.CNPG.Roles.Keycloak.Username = "keycloak"
	cfg.Values.CNPG.Roles.OpenFGA.Username = "openfga"
	cfg.Values.Keycloak.Operator.DB.Host = "platform-mesh-pg-rw.platform-mesh-system.svc.cluster.local"
	raw, err := json.Marshal(infra)
	if err != nil {
		return fmt.Errorf("invalid infra credential configuration")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("invalid infra credential configuration")
	}
	// Tilt opts in while disabling the infra service's Helm/OCM deployment.
	if !cfg.Values.Credentials.Enabled || !cfg.Values.CNPG.Enabled {
		return nil
	}
	namespace := inst.Namespace
	if templateVars["deploymentTechnology"] != deploymentTechArgoCD && cfg.TargetNamespace != "" {
		namespace = cfg.TargetNamespace
	}
	roles := []databaseRoleCredentials{cfg.Values.CNPG.Roles.Keycloak, cfg.Values.CNPG.Roles.OpenFGA}
	groups := make([][]credentialSource, 0, len(roles))
	for i, name := range []string{"cnpg-keycloak-user", "cnpg-openfga-user"} {
		role := roles[i]
		if role.Username == "" || role.ExistingSecret != "" && role.Password != "" {
			return fmt.Errorf("CNPG roles require a username and cannot combine existingSecret with password")
		}
		if role.ExistingSecret != "" {
			name = role.ExistingSecret
		}
		groups = append(groups, []credentialSource{{name: name, username: role.Username, password: role.Password, required: role.ExistingSecret != "", readOnly: role.ExistingSecret != ""}})
	}
	db := cfg.Values.Keycloak.Operator.DB
	if db.Username == "" {
		db.Username = cfg.Values.CNPG.Roles.Keycloak.Username
		if db.Password != "" {
			db.Username = "keycloak" // The chart's explicit DB Secret username default.
		}
	}
	if db.ExistingSecret != "" && db.Password != "" {
		return fmt.Errorf("keycloak db.existingSecret and db.password cannot be combined")
	}
	host := cfg.Values.CNPG.Cluster.Name + "-rw"
	shared := db.Host == host || db.Host == host+"."+namespace || db.Host == host+"."+namespace+".svc" || strings.HasPrefix(db.Host, host+"."+namespace+".svc.")
	if cfg.Values.Keycloak.Operator.Enabled && shared {
		name := db.ExistingSecret
		if name == "" {
			name = "keycloak-db-credentials"
		}
		if name == groups[0][0].name {
			groups[0][0].required = true
		} else {
			groups[0] = append(groups[0], credentialSource{name: name, username: db.Username, password: db.Password, required: db.ExistingSecret != "", readOnly: true})
		}
	}
	return r.createMissingCredentials(ctx, namespace, groups)
}

func (r *DeploymentSubroutine) createMissingCredentials(ctx context.Context, namespace string, groups [][]credentialSource) error {
	var pending []*corev1.Secret
	// Validate every group before creating anything, including legacy aliases.
	for _, group := range groups {
		var password, username string
		var missing []string
		for _, source := range group {
			if username != "" && username != source.username {
				return fmt.Errorf("keycloak and CNPG usernames must match")
			}
			username = source.username
			candidate := source.password
			if candidate == "" {
				secret := &corev1.Secret{}
				err := r.clientRuntime.Get(ctx, types.NamespacedName{Namespace: namespace, Name: source.name}, secret)
				switch {
				case apierrors.IsNotFound(err):
					if source.required {
						return fmt.Errorf("credential Secret %s/%s must already exist", namespace, source.name)
					}
					if !source.readOnly {
						missing = append(missing, source.name)
					}
				case err != nil:
					return fmt.Errorf("cannot read credential Secret %s/%s (%s)", namespace, source.name, apierrors.ReasonForError(err))
				default:
					if err := validateCredentialSecret(secret, username); err != nil {
						return err
					}
					candidate = string(secret.Data["password"])
				}
			}
			if candidate != "" {
				if password != "" && password != candidate {
					return fmt.Errorf("keycloak and CNPG passwords must match; existing Secrets were not changed")
				}
				password = candidate
			}
		}
		if len(missing) == 0 {
			continue
		}
		if password == "" {
			random := make([]byte, 32)
			if _, err := rand.Read(random); err != nil {
				return fmt.Errorf("cannot generate database credentials")
			}
			password = hex.EncodeToString(random)
		}
		for _, name := range missing {
			pending = append(pending, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
				Type:       corev1.SecretTypeOpaque,
				Data:       map[string][]byte{"username": []byte(username), "password": []byte(password)},
			})
		}
	}
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())
	for _, secret := range pending {
		if err := r.clientRuntime.Create(ctx, secret); err != nil {
			if apierrors.IsAlreadyExists(err) {
				winner := &corev1.Secret{}
				if readErr := r.clientRuntime.Get(ctx, types.NamespacedName{Namespace: namespace, Name: secret.Name}, winner); readErr == nil {
					if err := validateCredentialSecret(winner, string(secret.Data["username"])); err != nil {
						return err
					}
					if string(winner.Data["password"]) == string(secret.Data["password"]) {
						continue
					}
				}
				return fmt.Errorf("credential Secret %s/%s was created concurrently; retry reconciliation", namespace, secret.Name)
			}
			return fmt.Errorf("cannot create credential Secret %s/%s (%s)", namespace, secret.Name, apierrors.ReasonForError(err))
		}
		log.Info().Str("namespace", namespace).Str("secret", secret.Name).Msg("Created database credential Secret")
	}
	return nil
}

func validateCredentialSecret(secret *corev1.Secret, username string) error {
	if string(secret.Data["username"]) != username || len(secret.Data["password"]) == 0 || !utf8.Valid(secret.Data["password"]) {
		return fmt.Errorf("credential Secret %s/%s requires the configured username and a non-empty UTF-8 password", secret.Namespace, secret.Name)
	}
	return nil
}
