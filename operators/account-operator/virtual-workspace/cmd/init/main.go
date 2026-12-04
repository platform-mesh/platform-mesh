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

// Command access-virtual-workspace-init installs what the rbac provider of the access
// virtual workspace needs in kcp: the workspace
// <workspace-prefix>:<controllers-workspace>, the APIExport with its schema
// and endpoint slice, and the role of the server, bound to --server-user.
// Idempotent: the chart runs it as the init container of the server.
package main

import (
	"context"
	goflag "flag"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/pflag"

	"go.platform-mesh.io/account-operator/virtual-workspace/pkg/bootstrap"

	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
)

func main() {
	var (
		kubeconfig           string
		workspacePrefix      string
		controllersWorkspace string
		serverUsers          []string
		timeout              time.Duration
	)

	klog.InitFlags(goflag.CommandLine)
	pflag.CommandLine.AddGoFlagSet(goflag.CommandLine)

	pflag.StringVar(&kubeconfig, "kubeconfig", os.Getenv("KUBECONFIG"),
		"Path to the kubeconfig for the target kcp. Defaults to $KUBECONFIG.")
	pflag.StringVar(&workspacePrefix, "workspace-prefix", bootstrap.DefaultWorkspacePrefix,
		"Parent path the controllers workspace is created under, e.g. root:access.")
	pflag.StringVar(&controllersWorkspace, "controllers-workspace", bootstrap.DefaultControllersWorkspace,
		"Name of the workspace this component owns, created under --workspace-prefix. "+
			"Holds the APIExport and the role of the server.")
	pflag.StringSliceVar(&serverUsers, "server-user", nil,
		"User the server runs as, granted the controller role; repeatable, at least one. "+
			"kcp-operator mounts a client certificate, so this is its common name, e.g. "+
			"--server-user=access-virtual-workspace.")
	pflag.DurationVar(&timeout, "timeout", 3*time.Minute,
		"Overall time budget for installing and verifying.")
	pflag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := klog.FromContext(ctx)

	if kubeconfig == "" {
		logger.Error(nil, "--kubeconfig is required, or set KUBECONFIG")
		os.Exit(1)
	}
	if len(serverUsers) == 0 {
		logger.Error(nil, "--server-user is required")
		os.Exit(1)
	}

	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		logger.Error(err, "loading kubeconfig", "path", kubeconfig)
		os.Exit(1)
	}

	workspacePath, err := bootstrap.JoinWorkspacePath(workspacePrefix, controllersWorkspace)
	if err != nil {
		logger.Error(err, "invalid workspace configuration")
		os.Exit(1)
	}

	target, err := bootstrap.CreateWorkspacePath(ctx, cfg, workspacePath, bootstrap.DefaultWorkspaceType)
	if err != nil {
		logger.Error(err, "resolving workspace path", "path", workspacePath)
		os.Exit(1)
	}

	result, err := bootstrap.Bootstrap(ctx, target, bootstrap.Options{
		WorkspacePath: workspacePath,
		ServerUsers:   serverUsers,
		Timeout:       timeout,
	})
	if err != nil {
		logger.Error(err, "bootstrap failed")
		os.Exit(1)
	}

	logger.Info("bootstrap complete",
		"workspace", result.WorkspacePath,
		"apiExportEndpointSlice", result.APIExportEndpointSlice,
		"virtualWorkspaceURLs", result.VirtualWorkspaceURLs,
	)
	logger.Info("consumer workspaces opt in with an APIBinding to this export; "+
		"see config/examples/apibinding-consumer.yaml",
		"exportPath", result.WorkspacePath,
		"exportCluster", result.ExportsClusterRef,
	)
}
