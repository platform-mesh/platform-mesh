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

package invite_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger/testlogger"
	"go.platform-mesh.io/pm-keycloak-operator/internal/subroutine/invite"
	"go.platform-mesh.io/pm-keycloak-operator/internal/subroutine/mocks"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func configureOIDCProvider(t *testing.T, mux *http.ServeMux, baseURL string) {
	mux.HandleFunc("/realms/master/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		err := json.NewEncoder(w).Encode(&map[string]string{
			"issuer":                 fmt.Sprintf("%s/realms/master", baseURL),
			"authorization_endpoint": fmt.Sprintf("%s/realms/master/protocol/openid-connect/auth", baseURL),
			"token_endpoint":         fmt.Sprintf("%s/realms/master/protocol/openid-connect/token", baseURL),
		})
		assert.NoError(t, err)
	})

	mux.HandleFunc("/realms/master/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		err := json.NewEncoder(w).Encode(&map[string]string{
			"access_token": "token",
		})
		assert.NoError(t, err)
	})
}

func TestSubroutineProcess(t *testing.T) {
	testCases := []struct {
		desc               string
		obj                ctrlruntimeclient.Object
		config             *config.Config
		setupK8sMocks      func(m *mocks.MockClient)
		setupKeycloakMocks func(mux *http.ServeMux)
		expectErr          bool
	}{
		{
			desc: "user created with default password",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "password@acme.corp",
				},
			},
			config: &config.Config{
				SetDefaultPassword: true,
			},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					err := json.NewEncoder(w).Encode(&users)
					assert.NoError(t, err)
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")

					var body map[string]any
					err := json.NewDecoder(r.Body).Decode(&body)
					assert.NoError(t, err)

					credentials, ok := body["credentials"].([]any)
					assert.True(t, ok)
					assert.Len(t, credentials, 1)
					cred := credentials[0].(map[string]any)
					assert.Equal(t, "password", cred["type"])
					assert.Equal(t, "password", cred["value"])
					assert.Equal(t, true, cred["temporary"])

					w.WriteHeader(http.StatusCreated)
					body["id"] = "1234"
					users = append(users, body)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					clients := []map[string]any{
						{"id": "client-uuid", "clientId": "acme"},
					}
					err := json.NewEncoder(w).Encode(&clients)
					assert.NoError(t, err)
				})
				mux.HandleFunc("PUT /admin/realms/acme/users/{id}/execute-actions-email", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNoContent)
				})
			},
		},
		{
			desc: "user created with a permanent default password, active right away",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "password@acme.corp",
				},
			},
			config: &config.Config{
				SetDefaultPassword:       true,
				DefaultPasswordPermanent: true,
			},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					err := json.NewEncoder(w).Encode(&users)
					assert.NoError(t, err)
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")

					var body map[string]any
					err := json.NewDecoder(r.Body).Decode(&body)
					assert.NoError(t, err)

					credentials, ok := body["credentials"].([]any)
					assert.True(t, ok)
					assert.Len(t, credentials, 1)
					cred := credentials[0].(map[string]any)
					assert.Equal(t, "password", cred["type"])
					assert.Equal(t, "password", cred["value"])
					assert.Equal(t, false, cred["temporary"])
					_, hasRequiredActions := body["requiredActions"]
					assert.False(t, hasRequiredActions, "no required action: the user is active right away")

					w.WriteHeader(http.StatusCreated)
					body["id"] = "1234"
					users = append(users, body)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					clients := []map[string]any{
						{"id": "client-uuid", "clientId": "acme"},
					}
					err := json.NewEncoder(w).Encode(&clients)
					assert.NoError(t, err)
				})
				mux.HandleFunc("PUT /admin/realms/acme/users/{id}/execute-actions-email", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNoContent)
				})
			},
		},
		{
			desc: "user created and invitation email sent",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "example@acme.corp",
				},
			},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					err := json.NewEncoder(w).Encode(&users)
					assert.NoError(t, err)
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					user := map[string]any{}
					err := json.NewDecoder(r.Body).Decode(&user)
					assert.NoError(t, err)
					user["id"] = "1234"
					users = append(users, user)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					clients := []map[string]any{
						{"id": "client-uuid", "clientId": "acme"},
					}
					err := json.NewEncoder(w).Encode(&clients)
					assert.NoError(t, err)
				})
				mux.HandleFunc("PUT /admin/realms/acme/users/{id}/execute-actions-email", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNoContent)
				})
			},
		},
		{
			desc: "error listing users (500 from Keycloak)",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "error1@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"boom"}`))
				})
			},
		},
		{
			desc: "error creating user (POST returns 400)",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "error2@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				first := true
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					if first {
						first = false
						_ = json.NewEncoder(w).Encode([]map[string]any{})
						return
					}
					_ = json.NewEncoder(w).Encode([]map[string]any{
						{"id": "should-not-exist", "email": "error2@acme.corp"},
					})
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid user"}`))
				})
			},
		},
		{
			desc: "error fetching AccountInfo (not found)",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "missing@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					Return(fmt.Errorf("accountinfo not found")).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
			},
		},
		{
			desc: "error verifying client (500 from Keycloak)",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "clienterror@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					err := json.NewEncoder(w).Encode(&users)
					assert.NoError(t, err)
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					user := map[string]any{}
					err := json.NewDecoder(r.Body).Decode(&user)
					assert.NoError(t, err)
					user["id"] = "1234"
					users = append(users, user)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":"boom"}`))
				})
			},
		},
		{
			desc: "client does not exist yet, should requeue",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "requeue@acme.corp",
				},
			},
			expectErr: false,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients: map[string]pmcorev1alpha1.ClientInfo{
										"acme": {ClientID: "acme"},
									},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					err := json.NewEncoder(w).Encode(&users)
					assert.NoError(t, err)
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusCreated)
					user := map[string]any{}
					err := json.NewDecoder(r.Body).Decode(&user)
					assert.NoError(t, err)
					user["id"] = "1234"
					users = append(users, user)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					clients := []map[string]any{}
					err := json.NewEncoder(w).Encode(&clients)
					assert.NoError(t, err)
				})
			},
		},
		{
			desc: "organization name is empty in AccountInfo",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "empty@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "",
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
			},
		},
		{
			desc: "AccountInfo OIDC is nil",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "oidcnil@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: nil,
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(&users)
				})
			},
		},
		{
			desc: "organization not found in OIDC clients",
			obj: &pmkeycloakv1alpha1.Invite{
				Spec: pmkeycloakv1alpha1.InviteSpec{
					Email: "missingorg@acme.corp",
				},
			},
			expectErr: true,
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						accountInfo := &pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{
									Name: "acme",
								},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									IssuerURL: "https://keycloak/realms/acme",
									Clients:   map[string]pmcorev1alpha1.ClientInfo{},
								},
							},
						}
						*o.(*pmcorev1alpha1.AccountInfo) = *accountInfo
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(&users)
				})
			},
		},
		{
			desc: "user already exists, skipping invite",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "existing@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "existing-id", "email": "existing@acme.corp"}})
				})
			},
			expectErr: false,
		},
		{
			desc: "GET users returns invalid JSON",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("not-valid-json"))
				})
			},
			expectErr: true,
		},
		{
			desc: "GET clients returns invalid JSON",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
								},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("not-valid-json"))
				})
			},
			expectErr: true,
		},
		{
			desc: "POST users returns non-201 status",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
								},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{})
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "client-uuid", "clientId": "acme"}})
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
				})
			},
			expectErr: true,
		},
		{
			desc: "second GET users returns non-200",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
								},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				callCount := 0
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					callCount++
					w.Header().Set("Content-Type", "application/json")
					if callCount == 1 {
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode([]map[string]any{})
					} else {
						w.WriteHeader(http.StatusInternalServerError)
					}
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "client-uuid", "clientId": "acme"}})
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
				})
			},
			expectErr: true,
		},
		{
			desc: "second GET users returns invalid JSON",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
								},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				callCount := 0
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					callCount++
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					if callCount == 1 {
						_ = json.NewEncoder(w).Encode([]map[string]any{})
					} else {
						_, _ = w.Write([]byte("not-valid-json"))
					}
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "client-uuid", "clientId": "acme"}})
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
				})
			},
			expectErr: true,
		},
		{
			desc: "PUT execute-actions-email returns non-204 requeues",
			obj:  &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@acme.corp"}},
			setupK8sMocks: func(m *mocks.MockClient) {
				m.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
					RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
						*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
							Spec: pmcorev1alpha1.AccountInfoSpec{
								Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
								OIDC: &pmcorev1alpha1.OIDCInfo{
									Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
								},
							},
						}
						return nil
					}).Once()
			},
			setupKeycloakMocks: func(mux *http.ServeMux) {
				users := []map[string]any{}
				mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(users)
				})
				mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "client-uuid", "clientId": "acme"}})
				})
				mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusCreated)
					users = append(users, map[string]any{"id": "new-user-id", "email": "test@acme.corp"})
				})
				mux.HandleFunc("PUT /admin/realms/acme/users/{id}/execute-actions-email", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusOK) // should be 204
				})
			},
			expectErr: false, // a failed email requeues the Invite, it does not fail it
		},
	}
	for _, test := range testCases {
		t.Run(test.desc, func(t *testing.T) {
			mux := http.NewServeMux()
			srv := httptest.NewServer(mux)
			defer srv.Close()

			configureOIDCProvider(t, mux, srv.URL)
			ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

			k8s := mocks.NewMockClient(t)
			if test.setupK8sMocks != nil {
				test.setupK8sMocks(k8s)
			}

			kcpClientGetter := mocks.NewMockKCPClientGetter(t)
			kcpClientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, "core#cluster1").Return(k8s, nil).Maybe()

			if test.setupKeycloakMocks != nil {
				test.setupKeycloakMocks(mux)
			}

			cfg := &config.Config{
				Keycloak: config.KeycloakConfig{
					BaseURL:  srv.URL,
					ClientID: "security-operator",
				},
				BaseDomain: "portal.dev.local:8443",
			}
			if test.config != nil {
				cfg.SetDefaultPassword = test.config.SetDefaultPassword
				cfg.DefaultPasswordPermanent = test.config.DefaultPasswordPermanent
			}

			s, err := invite.New(ctx, cfg, kcpClientGetter)
			assert.NoError(t, err)

			l := testlogger.New()
			ctx = l.WithContext(t.Context())

			ctx = mccontext.WithCluster(ctx, "keycloak#cluster1")

			_, processErr := s.Process(ctx, test.obj)
			if test.expectErr {
				assert.NotNil(t, processErr, "expected an error")
			} else {
				assert.Nil(t, processErr, "did not expect an error")
			}
		})
	}
}

func TestInviteNew_OIDCProviderError(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Deliberately omit OIDC discovery endpoint so oidc.NewProvider fails.
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

	_, err := invite.New(ctx, &config.Config{
		Keycloak: config.KeycloakConfig{BaseURL: srv.URL, ClientID: "security-operator"},
	}, nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "creating OIDC provider")
}

func TestInviteSubroutine_NoClusterInContext(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	configureOIDCProvider(t, mux, srv.URL)
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

	kcpClientGetter := mocks.NewMockKCPClientGetter(t)
	s, err := invite.New(ctx, &config.Config{
		Keycloak:   config.KeycloakConfig{BaseURL: srv.URL, ClientID: "security-operator"},
		BaseDomain: "portal.dev.local",
	}, kcpClientGetter)
	assert.NoError(t, err)

	l := testlogger.New()
	// Deliberately omit mccontext.WithCluster so ClusterFrom returns !ok.
	ctx = l.WithContext(t.Context())

	_, processErr := s.Process(ctx, &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@test.com"}})
	assert.Error(t, processErr)
	assert.Contains(t, processErr.Error(), "failed to get cluster from context")
}

func TestInviteSubroutine_GetClientFails(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	configureOIDCProvider(t, mux, srv.URL)
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

	kcpClientGetter := mocks.NewMockKCPClientGetter(t)
	kcpClientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, "core#cluster1").Return(nil, fmt.Errorf("cluster not found"))

	s, err := invite.New(ctx, &config.Config{
		Keycloak:   config.KeycloakConfig{BaseURL: srv.URL, ClientID: "security-operator"},
		BaseDomain: "portal.dev.local",
	}, kcpClientGetter)
	assert.NoError(t, err)

	l := testlogger.New()
	ctx = l.WithContext(t.Context())
	ctx = mccontext.WithCluster(ctx, "keycloak#cluster1")

	_, processErr := s.Process(ctx, &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@test.com"}})
	assert.Error(t, processErr)
	assert.Contains(t, processErr.Error(), "failed to get client for cluster")
}

// TestInviteSubroutine_ClusterNotEngagedYet locks in that a cluster the core
// provider has not engaged yet is a pending requeue, not an error.
func TestInviteSubroutine_ClusterNotEngagedYet(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	configureOIDCProvider(t, mux, srv.URL)
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

	kcpClientGetter := mocks.NewMockKCPClientGetter(t)
	kcpClientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, "core#cluster1").
		Return(nil, fmt.Errorf("getting cluster: %w", multicluster.ErrClusterNotFound))

	s, err := invite.New(ctx, &config.Config{
		Keycloak:   config.KeycloakConfig{BaseURL: srv.URL, ClientID: "security-operator"},
		BaseDomain: "portal.dev.local",
	}, kcpClientGetter)
	require.NoError(t, err)

	ctx = mccontext.WithCluster(testlogger.New().WithContext(t.Context()), "keycloak#cluster1")

	res, processErr := s.Process(ctx, &pmkeycloakv1alpha1.Invite{Spec: pmkeycloakv1alpha1.InviteSpec{Email: "test@test.com"}})

	require.NoError(t, processErr)
	assert.True(t, res.IsPending())
}

func TestHelperFunctions(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	configureOIDCProvider(t, mux, srv.URL)
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client())

	s, err := invite.New(ctx, &config.Config{
		Keycloak: config.KeycloakConfig{
			BaseURL:  srv.URL,
			ClientID: "security-operator",
		},
	}, nil)
	assert.NoError(t, err)

	assert.Equal(t, "Invite", s.GetName())
}

// fakeKeycloak serves the Keycloak admin endpoints that the Invite subroutine uses.
type fakeKeycloak struct {
	users         []map[string]any
	emailRequests map[string]int
	emailStatus   int
}

func newFakeKeycloak(t *testing.T, mux *http.ServeMux) *fakeKeycloak {
	kc := &fakeKeycloak{emailRequests: map[string]int{}, emailStatus: http.StatusNoContent}
	mux.HandleFunc("GET /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "true", r.URL.Query().Get("exact"))
		brief := r.URL.Query().Get("briefRepresentation") == "true"
		found := []map[string]any{}
		for _, u := range kc.users {
			if u["email"] == r.URL.Query().Get("email") {
				if brief { // Keycloak omits the required actions in the brief representation.
					u = maps.Clone(u)
					delete(u, "requiredActions")
				}
				found = append(found, u)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(found)
	})
	mux.HandleFunc("GET /admin/realms/acme/clients", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "client-uuid", "clientId": "acme"}})
	})
	mux.HandleFunc("POST /admin/realms/acme/users", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		body["id"] = fmt.Sprintf("user-%d", len(kc.users))
		body["createdTimestamp"] = time.Now().UnixMilli()
		kc.users = append(kc.users, body)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("PUT /admin/realms/acme/users/{id}/execute-actions-email", func(w http.ResponseWriter, r *http.Request) {
		kc.emailRequests[r.PathValue("id")]++
		w.WriteHeader(kc.emailStatus)
	})
	return kc
}

func (kc *fakeKeycloak) totalEmails() int {
	n := 0
	for _, c := range kc.emailRequests {
		n += c
	}
	return n
}

func newEmailTestSubroutine(t *testing.T) (context.Context, *fakeKeycloak, interface {
	Process(context.Context, ctrlruntimeclient.Object) (subroutines.Result, error)
}) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	configureOIDCProvider(t, mux, srv.URL)
	kc := newFakeKeycloak(t, mux)

	k8s := mocks.NewMockClient(t)
	k8s.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "account"}, mock.AnythingOfType("*v1alpha1.AccountInfo"), mock.Anything).
		RunAndReturn(func(ctx context.Context, nn types.NamespacedName, o ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
			*o.(*pmcorev1alpha1.AccountInfo) = pmcorev1alpha1.AccountInfo{
				Spec: pmcorev1alpha1.AccountInfoSpec{
					Organization: pmcorev1alpha1.AccountLocation{Name: "acme"},
					OIDC: &pmcorev1alpha1.OIDCInfo{
						Clients: map[string]pmcorev1alpha1.ClientInfo{"acme": {ClientID: "acme"}},
					},
				},
			}
			return nil
		}).Maybe()
	kcpClientGetter := mocks.NewMockKCPClientGetter(t)
	kcpClientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, "core#cluster1").Return(k8s, nil).Maybe()

	s, err := invite.New(context.WithValue(t.Context(), oauth2.HTTPClient, srv.Client()), &config.Config{
		Keycloak:   config.KeycloakConfig{BaseURL: srv.URL, ClientID: "security-operator"},
		BaseDomain: "portal.dev.local:8443",
	}, kcpClientGetter)
	require.NoError(t, err)
	return mccontext.WithCluster(testlogger.New().WithContext(t.Context()), "keycloak#cluster1"), kc, s
}

func newInvite(email string, created time.Time) *pmkeycloakv1alpha1.Invite {
	return &pmkeycloakv1alpha1.Invite{
		ObjectMeta: metav1.ObjectMeta{Name: "invite", CreationTimestamp: metav1.NewTime(created)},
		Spec:       pmkeycloakv1alpha1.InviteSpec{Email: email},
	}
}

func emailCondition(obj *pmkeycloakv1alpha1.Invite) *metav1.Condition {
	return meta.FindStatusCondition(obj.Status.Conditions, invite.InvitationEmailSentCondition)
}

// TestInviteEmailRetriedAfterFailure covers a failed invitation email: the Invite is ready,
// because the user exists, but it is requeued, and a later reconcile sends the email again,
// also when the status write was lost. A sent email is not repeated.
func TestInviteEmailRetriedAfterFailure(t *testing.T) {
	ctx, kc, s := newEmailTestSubroutine(t)
	created := time.Now().Add(-time.Minute)

	// The user is created, but Keycloak rejects the email.
	kc.emailStatus = http.StatusInternalServerError
	obj := newInvite("retry@acme.corp", created)
	res, err := s.Process(ctx, obj)
	require.NoError(t, err, "a mail problem must not block the Invite")
	assert.True(t, res.IsContinue())
	assert.Positive(t, res.Requeue(), "the email is retried")
	require.Len(t, kc.users, 1)
	assert.Equal(t, 1, kc.totalEmails())
	require.NotNil(t, emailCondition(obj))
	assert.Equal(t, metav1.ConditionFalse, emailCondition(obj).Status)
	assert.Equal(t, invite.ReasonEmailFailed, emailCondition(obj).Reason)
	assert.Equal(t, "Keycloak returned 500 Internal Server Error", emailCondition(obj).Message)

	// The status write was lost: the next reconcile sees an Invite without the condition.
	// The user was created for this Invite and did not finish the setup, so the email is sent again.
	kc.emailStatus = http.StatusNoContent
	obj = newInvite("retry@acme.corp", created)
	res, err = s.Process(ctx, obj)
	require.NoError(t, err)
	assert.Zero(t, res.Requeue())
	assert.Len(t, kc.users, 1)
	assert.Equal(t, 2, kc.totalEmails())
	assert.Equal(t, metav1.ConditionTrue, emailCondition(obj).Status)

	// The email was accepted, so it is not sent again and keeps its Sent reason.
	_, err = s.Process(ctx, obj)
	require.NoError(t, err)
	assert.Equal(t, 2, kc.totalEmails())
	assert.Equal(t, metav1.ConditionTrue, emailCondition(obj).Status)
	assert.Equal(t, invite.ReasonEmailSent, emailCondition(obj).Reason)
}

// TestInviteEmailNotSentToOtherUsers checks that a pending Invite does not send the account
// setup email to a user that it did not create.
func TestInviteEmailNotSentToOtherUsers(t *testing.T) {
	inviteCreated := time.Now().Add(-time.Minute)
	testCases := []struct {
		desc  string
		email string
		user  map[string]any
	}{
		{
			desc:  "user created before the Invite",
			email: "old@acme.corp",
			user: map[string]any{"id": "old", "email": "old@acme.corp", "requiredActions": []string{invite.RequiredActionUpdatePassword},
				"createdTimestamp": inviteCreated.Add(-time.Hour).UnixMilli()},
		},
		{
			desc:  "user finished the account setup",
			email: "done@acme.corp",
			user:  map[string]any{"id": "done", "email": "done@acme.corp", "createdTimestamp": time.Now().UnixMilli()},
		},
		{
			desc:  "spec.email changed to an existing user after a failed email",
			email: "other@acme.corp",
			user: map[string]any{"id": "other", "email": "other@acme.corp", "requiredActions": []string{invite.RequiredActionUpdatePassword},
				"createdTimestamp": inviteCreated.Add(-time.Hour).UnixMilli()},
		},
	}
	for _, test := range testCases {
		t.Run(test.desc, func(t *testing.T) {
			ctx, kc, s := newEmailTestSubroutine(t)
			kc.users = append(kc.users, test.user)

			obj := newInvite(test.email, inviteCreated)
			obj.Generation = 2
			obj.Status.Conditions = []metav1.Condition{{
				Type: invite.InvitationEmailSentCondition, Status: metav1.ConditionFalse, Reason: invite.ReasonEmailFailed, ObservedGeneration: 1,
			}}
			_, err := s.Process(ctx, obj)
			require.NoError(t, err)
			assert.Equal(t, 0, kc.totalEmails())
			assert.Len(t, kc.users, 1)
			cond := emailCondition(obj)
			require.NotNil(t, cond)
			assert.Equal(t, metav1.ConditionTrue, cond.Status)
			assert.Equal(t, invite.ReasonUserAlreadyExists, cond.Reason)
			assert.Equal(t, int64(2), cond.ObservedGeneration)
		})
	}
}

// TestInviteEmailRetriedAfterEmailChange checks that a sent email for an earlier spec.email does
// not stop the retry for the current address.
func TestInviteEmailRetriedAfterEmailChange(t *testing.T) {
	ctx, kc, s := newEmailTestSubroutine(t)

	// Generation 1: the email to Alice is accepted.
	obj := newInvite("alice@acme.corp", time.Now().Add(-time.Hour))
	obj.Generation = 1
	_, err := s.Process(ctx, obj)
	require.NoError(t, err)
	require.Equal(t, 1, kc.totalEmails())
	require.True(t, meta.IsStatusConditionTrue(obj.Status.Conditions, invite.InvitationEmailSentCondition))
	persisted := obj.Status.DeepCopy()

	// Generation 2: spec.email changes to Bob. Bob is created, Keycloak rejects the email,
	// and the status write is lost, so the status still has the True condition for Alice.
	kc.emailStatus = http.StatusInternalServerError
	obj.Spec.Email = "bob@acme.corp"
	obj.Generation = 2
	res, err := s.Process(ctx, obj)
	require.NoError(t, err)
	require.Positive(t, res.Requeue())
	require.Len(t, kc.users, 2)
	obj.Status = *persisted

	// The next reconcile must send the email to Bob.
	kc.emailStatus = http.StatusNoContent
	_, err = s.Process(ctx, obj)
	require.NoError(t, err)
	assert.Equal(t, 2, kc.emailRequests["user-1"])
	assert.Equal(t, int64(2), emailCondition(obj).ObservedGeneration)
	assert.True(t, meta.IsStatusConditionTrue(obj.Status.Conditions, invite.InvitationEmailSentCondition))
}
