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

// Package server is the command that runs the roles of the
// kubernetes-graphql-gateway in one process.
package server

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"

	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/kubernetes-graphql-gateway/cmd/gateway"
	"go.platform-mesh.io/kubernetes-graphql-gateway/cmd/listener"
	gatewayoptions "go.platform-mesh.io/kubernetes-graphql-gateway/gateway/options"
	listeneroptions "go.platform-mesh.io/kubernetes-graphql-gateway/listener/options"

	genericapiserver "k8s.io/apiserver/pkg/server"
	logsv1 "k8s.io/component-base/logs/api/v1"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

// Role is a part of the kubernetes-graphql-gateway. A process runs any
// number of them: all of them by default, or a subset when the roles are
// spread over several Deployments.
type Role string

const (
	// RoleListener watches the clusters and generates their schemas.
	RoleListener Role = "listener"
	// RoleGateway serves GraphQL from the schemas of the listener.
	RoleGateway Role = "gateway"
)

// AllRoles returns every role, in the order the command starts them.
func AllRoles() []Role {
	return []Role{RoleListener, RoleGateway}
}

type command struct {
	roles    *commonroles.Flag[Role]
	listener *listeneroptions.Options
	gateway  *gatewayoptions.Options
}

// NewCommand returns the server command.
func NewCommand() *cobra.Command {
	c := &command{
		roles:    commonroles.NewFlag(AllRoles()...),
		listener: listeneroptions.NewOptions(),
		gateway:  gatewayoptions.NewOptions(),
	}

	cmd := &cobra.Command{
		Use:   "server",
		Short: "Run the kubernetes-graphql-gateway: all of its roles in one process, or the ones named by --roles",
		Long: `Run the kubernetes-graphql-gateway.

It is made of roles:

  listener  watches the clusters and generates their GraphQL schemas
  gateway   serves GraphQL from the schemas of the listener

By default both run in this process, and the listener hands the schemas to
the gateway the way --schema-handler says: through --schemas-dir, or over
gRPC from --grpc-listen-addr to --grpc-listener-address, which default to the
same local port. To run a role in a Deployment of its own, name it in --roles
there and leave it out everywhere else.`,
		RunE: c.run,
	}

	// The logging flags, --schema-handler and --schemas-dir are flags of both
	// roles: they are the listener's here, and run copies them to the gateway.
	c.listener.AddFlags(cmd.Flags())
	gatewayFlags := pflag.NewFlagSet("gateway", pflag.ContinueOnError)
	c.gateway.AddFlags(gatewayFlags)
	cmd.Flags().AddFlagSet(gatewayFlags) // leaves out the flags that are there already
	c.roles.AddFlag(cmd.Flags())
	return cmd
}

func (c *command) run(cmd *cobra.Command, args []string) error {
	c.gateway.Logs = c.listener.Logs
	c.gateway.SchemaHandler = c.listener.SchemaHandler
	c.gateway.SchemasDir = c.listener.SchemasDir

	if err := logsv1.ValidateAndApply(c.listener.Logs, nil); err != nil {
		return err
	}
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))
	log.SetLogger(klog.NewKlogr())

	g, ctx := errgroup.WithContext(genericapiserver.SetupSignalContext())
	for _, role := range c.roles.Roles {
		run := func(ctx context.Context) error { return listener.Run(ctx, c.listener) }
		if role == RoleGateway {
			run = func(ctx context.Context) error { return gateway.Run(ctx, c.gateway) }
		}
		g.Go(func() error {
			if err := run(ctx); err != nil {
				return fmt.Errorf("%s role: %w", role, err)
			}
			return nil
		})
	}
	return g.Wait()
}
