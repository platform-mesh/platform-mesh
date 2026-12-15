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

package tenant

import (
	"context"
	"fmt"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/oidc"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Authenticate logs the user with the email in to the organization org with
// the password, whatever the identity provider of the installation, and
// returns their ID token (see WithToken).
//
// With Keycloak it is Login: the realm of the organization, through a
// browser login. With any other provider it is the password grant at the
// issuer the AccountInfo of the organization names, with the kubectl client
// and scopes the kubeconfigs of the portal use; the provider has to allow
// the grant (Dex: passwordConnector local, as quickstart and Tilt set it).
func Authenticate(ctx context.Context, inst pm.Installation, org, email, password string) (string, error) {
	kcp, err := inst.KCP(ctx)
	if err != nil {
		return "", err
	}
	features, err := pm.FeaturesOf(ctx, inst)
	if err != nil {
		return "", err
	}
	if features.Has(pm.WithKeycloak) {
		kc, err := inst.Keycloak(ctx)
		if err != nil {
			return "", err
		}
		return Login(ctx, kcp, kc, org, email, password)
	}

	admin, err := NewClient(kcp, OrganizationPath(org))
	if err != nil {
		return "", err
	}
	info := &pmcorev1alpha1.AccountInfo{}
	if err := admin.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountInfo}, info); err != nil {
		return "", fmt.Errorf("the AccountInfo of organization %s: %w", org, err)
	}
	if info.Spec.OIDC == nil || info.Spec.OIDC.IssuerURL == "" || info.Spec.OIDC.Clients[KubectlClient].ClientID == "" {
		return "", fmt.Errorf("the AccountInfo of organization %s names no issuer with a %s client", org, KubectlClient)
	}
	// The issuer is served under the address of the portal, so the client
	// of the portal trusts its certificate.
	_, httpClient, err := inst.Portal(ctx)
	if err != nil {
		return "", err
	}
	client := info.Spec.OIDC.Clients[KubectlClient]
	tokens, err := oidc.PasswordLogin(ctx, httpClient, oidc.Client{
		Issuer: info.Spec.OIDC.IssuerURL,
		ID:     client.ClientID,
		Secret: client.ClientSecret,
		Scopes: info.Spec.OIDC.Scopes,
	}, email, password)
	if err != nil {
		return "", err
	}
	return tokens.IDToken, nil
}
