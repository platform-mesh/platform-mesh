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

package components

import (
	"context"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	authorizationkcp "go.platform-mesh.io/apis/authorization/kcp"
	authzapp "go.platform-mesh.io/authorization-controller/pkg/app"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	AuthorizationControllerName = "authorization-controller"
	authorizationWriter         = "platform-mesh:authorization-controller"
	authorizationReader         = "platform-mesh:authorization-controller-read"
	systemExport                = "system.platform-mesh.io"
)

// AuthorizationController serves the role binding reconciliation of pm start.
func AuthorizationController(kube bool) Component {
	return Component{
		Name:     AuthorizationControllerName,
		Bindings: []string{pmauthorization.GroupName, systemExport, providersExport},
		Manifests: []string{
			"01-platform-mesh-system/apiexport-authorization.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiexportendpointslice-authorization.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiresourceschema-identityproviderconfigurations.core.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiresourceschema-apiexportpolicies.core.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiexport-system.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiresourceschema-providers.providers.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiresourceschema-providerpermissions.providers.platform-mesh.io.yaml",
			"01-platform-mesh-system/apiexport-providers.platform-mesh.io.yaml",
		},
		Objects: func(_ *rest.Config) ([]*unstructured.Unstructured, error) {
			return authorizationObjects(kube)
		},
		Run: func(ctx context.Context, env Env) error {
			config := authzapp.Config{Backend: pmauthorization.BackendKube, ExportWorkspace: env.Platform.System.String()}
			var client fga.OpenFGAServiceClient
			if env.OpenFGA != nil {
				config.Backend = pmauthorization.BackendOpenFGA
				client = env.OpenFGA.Client
			}
			// APIExport virtual workspaces delegate impersonation authorization.
			// Use the local shard transport to assume the two scoped identities.
			shardConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
				&clientcmd.ClientConfigLoadingRules{ExplicitPath: env.Kubeconfig},
				&clientcmd.ConfigOverrides{CurrentContext: "shard-base"},
			).ClientConfig()
			if err != nil {
				return err
			}
			writer := rest.CopyConfig(shardConfig)
			writer.Impersonate = rest.ImpersonationConfig{UserName: authorizationWriter}
			reader := rest.CopyConfig(shardConfig)
			reader.Impersonate = rest.ImpersonationConfig{UserName: authorizationReader}
			return authzapp.Run(ctx, writer, reader, config, client)
		},
	}
}

func authorizationObjects(kube bool) ([]*unstructured.Unstructured, error) {
	var objects []*unstructured.Unstructured
	for _, access := range []struct {
		user    string
		exports []string
		verbs   []string
	}{
		{authorizationWriter, []string{pmauthorization.GroupName}, []string{"*"}},
		{authorizationReader, []string{coreExport, providersExport}, []string{"get", "list", "watch"}},
	} {
		role := &rbacv1.ClusterRole{
			TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
			ObjectMeta: metav1.ObjectMeta{Name: access.user},
			Rules: []rbacv1.PolicyRule{
				{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexports/content"}, ResourceNames: access.exports, Verbs: access.verbs},
				{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexportendpointslices", "apibindings"}, Verbs: []string{"get", "list", "watch"}},
				{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
				{NonResourceURLs: []string{"/api", "/api/*", "/apis", "/apis/*", "/clusters/*", "/services", "/services/*"}, Verbs: []string{"get"}},
			},
		}
		if kube && access.user == authorizationWriter {
			role.Rules = append(role.Rules, rbacv1.PolicyRule{
				APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexports/content"},
				ResourceNames: []string{pmauthorization.PolicyExportName}, Verbs: authorizationkcp.PolicyVerbs(),
			})
		}
		binding := &rbacv1.ClusterRoleBinding{
			TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding"},
			ObjectMeta: metav1.ObjectMeta{Name: access.user},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: access.user},
			Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: access.user}},
		}
		for _, object := range []runtime.Object{role, binding} {
			value, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
			if err != nil {
				return nil, err
			}
			objects = append(objects, &unstructured.Unstructured{Object: value})
		}
	}
	return objects, nil
}
