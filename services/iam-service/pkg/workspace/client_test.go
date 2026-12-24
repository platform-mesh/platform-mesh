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

package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

type testCluster struct {
	cluster.Cluster
	scheme     *runtime.Scheme
	mapper     meta.RESTMapper
	httpClient *http.Client
}

func (c testCluster) GetConfig() *rest.Config        { return &rest.Config{Host: "https://kcp.example"} }
func (c testCluster) GetScheme() *runtime.Scheme     { return c.scheme }
func (c testCluster) GetRESTMapper() meta.RESTMapper { return c.mapper }
func (c testCluster) GetHTTPClient() *http.Client    { return c.httpClient }

type testProvider struct {
	multicluster.Provider
	cluster cluster.Cluster
}

func (p testProvider) Get(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return p.cluster, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestProviderClientsReadCurrentBindingsAfterMutation(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, rbacv1.AddToScheme(scheme))
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{rbacv1.SchemeGroupVersion})
	mapper.AddSpecific(rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"),
		rbacv1.SchemeGroupVersion.WithResource("clusterrolebindings"), rbacv1.SchemeGroupVersion.WithResource("clusterrolebinding"), meta.RESTScopeRoot)
	var objects []rbacv1.ClusterRoleBinding
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		var data any
		switch req.Method {
		case http.MethodPost:
			var binding rbacv1.ClusterRoleBinding
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if _, _, err := serializer.NewCodecFactory(scheme).UniversalDeserializer().Decode(body, nil, &binding); err != nil {
				return nil, err
			}
			objects = []rbacv1.ClusterRoleBinding{binding}
			data = binding
		case http.MethodDelete:
			objects = nil
			data = metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess}
		case http.MethodGet:
			data = &rbacv1.ClusterRoleBindingList{
				TypeMeta: metav1.TypeMeta{Kind: "ClusterRoleBindingList", APIVersion: rbacv1.SchemeGroupVersion.String()},
				Items:    objects,
			}
		default:
			t.Fatalf("unexpected method %s", req.Method)
		}
		body, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	factory := ProviderClients{Provider: testProvider{cluster: testCluster{
		scheme: scheme, mapper: mapper, httpClient: &http.Client{Transport: transport},
	}}}
	c, err := factory.New(t.Context(), "workspace")
	require.NoError(t, err)
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "assignment"}}
	require.NoError(t, c.Create(t.Context(), binding))
	var actual rbacv1.ClusterRoleBindingList
	require.NoError(t, c.List(t.Context(), &actual, ctrlruntimeclient.MatchingLabels{"managed": "true"}))
	require.Len(t, actual.Items, 1)
	require.NoError(t, c.Delete(t.Context(), binding))
	require.NoError(t, c.List(t.Context(), &actual))
	require.Empty(t, actual.Items)
}
