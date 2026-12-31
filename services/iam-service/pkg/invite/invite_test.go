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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/invite"

	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

type workspaces map[string]ctrlruntimeclient.Client

func (w workspaces) New(_ context.Context, path multicluster.ClusterName) (ctrlruntimeclient.Client, error) {
	if c, ok := w[string(path)]; ok {
		return c, nil
	}
	return nil, errors.New("unknown workspace")
}

type idm struct {
	known map[string]bool
	err   error
}

func (i idm) UserByMail(_ context.Context, email string) (*graph.User, error) {
	if i.err != nil {
		return nil, i.err
	}
	if i.known[email] {
		return &graph.User{Email: email}, nil
	}
	return nil, nil
}

func testContext(t *testing.T) context.Context {
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	return logger.SetLoggerInContext(t.Context(), log)
}

func newClient(t *testing.T) ctrlruntimeclient.Client {
	s := runtime.NewScheme()
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(s))
	return fake.NewClientBuilder().WithScheme(s).Build()
}

func TestWorkspacePath(t *testing.T) {
	require.Equal(t, "root:orgs:org-a", invite.WorkspacePath(graph.ResourceContext{Group: "core.platform-mesh.io", Kind: "Account", Resource: &graph.Resource{Name: "org-a"}, AccountPath: "root:orgs"}))
	require.Equal(t, "root:orgs:org-a", invite.WorkspacePath(graph.ResourceContext{Kind: "Namespace", Resource: &graph.Resource{Name: "default"}, AccountPath: "root:orgs:org-a"}))
}

func TestEmailToLabelValue(t *testing.T) {
	v := invite.EmailToLabelValue("a@example.com")
	require.Len(t, v, 40)
	require.Equal(t, v, invite.EmailToLabelValue("a@example.com"))
	require.NotEqual(t, v, invite.EmailToLabelValue("b@example.com"))
}

func TestEnsureInvited(t *testing.T) {
	rctx := graph.ResourceContext{Group: "core.platform-mesh.io", Kind: "Account", Resource: &graph.Resource{Name: "org-a"}, AccountPath: "root:orgs"}
	for _, test := range []struct {
		name        string
		idm         idm
		workspaces  bool
		email       string
		wantErr     bool
		wantInvites int
	}{
		{name: "known user", idm: idm{known: map[string]bool{"a@example.com": true}}, workspaces: true, email: "a@example.com"},
		{name: "unknown user", idm: idm{}, workspaces: true, email: "a@example.com", wantInvites: 1},
		{name: "IDM failure", idm: idm{err: errors.New("down")}, workspaces: true, email: "a@example.com", wantErr: true},
		{name: "workspace failure", idm: idm{}, email: "a@example.com", wantErr: true},
		{name: "invalid email", idm: idm{}, workspaces: true, email: "not-an-email", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := testContext(t)
			c := newClient(t)
			ws := workspaces{}
			if test.workspaces {
				ws["root:orgs:org-a"] = c
			}
			err := invite.New(ws, test.idm).EnsureInvited(ctx, test.email, rctx)
			require.Equal(t, test.wantErr, err != nil, "error: %v", err)
			var list pmkeycloakv1alpha1.InviteList
			require.NoError(t, c.List(ctx, &list))
			require.Len(t, list.Items, test.wantInvites)
		})
	}
}

func TestCreateIfNotExistsIsIdempotent(t *testing.T) {
	ctx := testContext(t)
	c := newClient(t)
	require.NoError(t, invite.CreateIfNotExists(ctx, c, "a@example.com"))
	require.NoError(t, invite.CreateIfNotExists(ctx, c, "a@example.com"))
	var list pmkeycloakv1alpha1.InviteList
	require.NoError(t, c.List(ctx, &list))
	require.Len(t, list.Items, 1)
	require.Equal(t, invite.EmailToLabelValue("a@example.com"), list.Items[0].Labels[invite.EmailHashLabel])
}

func TestInviteWithoutClientFactory(t *testing.T) {
	for _, email := range []string{"", "  ", "unknown@example.com"} {
		t.Run(email, func(t *testing.T) {
			err := invite.New(nil, idm{}).EnsureInvited(testContext(t), email, graph.ResourceContext{})
			require.Error(t, err)
		})
	}
}
