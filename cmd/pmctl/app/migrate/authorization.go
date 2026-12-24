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

package migrate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	fga "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/golang-commons/kcpconfig"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func authorizationBindings() Migration {
	return Migration{
		Name:    "authorization-bindings",
		Version: "26.12.0", MinimumSourceVersion: "26.11.0",
		Summary: "Stop authorization writers and copy account and namespace roles to Kubernetes bindings",
		Before:  prepareAuthorization,
		After:   resumeAuthorization,
	}
}

func prepareAuthorization(ctx context.Context, e *Env) error {
	instances := e.dynamic.Resource(platformMeshGVR).Namespace(e.Namespace)
	instance, err := instances.Get(ctx, platformMesh, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if installed, _, err := unstructured.NestedString(instance.Object, "status", "authorization", "backend"); err != nil || installed != "" {
		return err
	}
	if instance.GetAnnotations()[pmauthorization.MigratedBackendAnnotation] != "" {
		return e.verifyPrepared(ctx, instance)
	}

	changes, err := e.writerPause(ctx, instance)
	if err != nil {
		return err
	}
	if err := e.step("Backing up the installation profile", func() error { _, err := e.saveProfile(ctx, "authorization-profile.yaml"); return err }); err != nil {
		return err
	}
	clientFor, err := e.workspaceClients(ctx)
	if err != nil {
		return err
	}
	root, err := clientFor("root")
	if err != nil {
		return err
	}
	var orgType kcptenancyv1alpha1.WorkspaceType
	if err := root.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "org"}, &orgType); err != nil {
		return err
	}
	backend := pmauthorization.BackendKube
	for _, ref := range orgType.Spec.Extend.With {
		if ref.Name == "openfga" || ref.Name == "security" {
			backend = pmauthorization.BackendOpenFGA
		}
	}
	orgs, err := clientFor("root:orgs")
	if err != nil {
		return err
	}
	inventory := &authorizationInventory{orgs: orgs}
	openFGA := backend == pmauthorization.BackendOpenFGA
	if err := e.step("Checking account inventory", func() error { return inventory.collect(ctx, clientFor, orgs, openFGA, migrationOrganization{}) }); err != nil {
		return err
	}

	// The old Account webhook must be up to mark existing creators. Only
	// accounts created after the cutover should receive a new creator binding.
	if err := inventory.markCreators(ctx); err != nil {
		return err
	}
	e.notef("Stopping authorization writers. Keep the installation in maintenance until the upgrade completes.")
	if err := e.step("Stopping authorization writers", func() error {
		if err := e.setProfile(ctx, changes); err != nil {
			return err
		}
		return e.waitWriters(ctx, true)
	}); err != nil {
		return err
	}
	frozen := &authorizationInventory{orgs: orgs}
	if err := frozen.collect(ctx, clientFor, orgs, openFGA, migrationOrganization{}); err != nil {
		return err
	}
	if !inventory.sameAccounts(frozen) {
		return fmt.Errorf("account inventory changed during maintenance, restore the previous writers and retry")
	}
	if openFGA && len(frozen.accounts) > 0 {
		if err := e.step("Importing OpenFGA role assignments", func() error { return e.importOpenFGARoles(ctx, frozen) }); err != nil {
			return err
		}
	}
	var state authorizationState
	if err := e.step("Comparing bindings with the frozen inventory", func() error {
		var err error
		state, err = frozen.snapshot(ctx, instance, string(backend))
		return err
	}); err != nil {
		return err
	}
	if openFGA && len(frozen.accounts) > 0 {
		if err := e.step("Transferring creator tuple ownership", func() error { return frozen.releaseCreatorTuples(ctx) }); err != nil {
			return err
		}
	}
	if err := e.requireStoppedWriters(ctx); err != nil {
		return err
	}
	if err := e.saveState(state); err != nil {
		return err
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
		"uid": instance.GetUID(), "annotations": map[string]string{pmauthorization.MigratedBackendAnnotation: string(backend)},
	}})
	if err != nil {
		return err
	}
	_, err = instances.Patch(ctx, platformMesh, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

func (i *authorizationInventory) sameAccounts(other *authorizationInventory) bool {
	if len(i.accounts) != len(other.accounts) {
		return false
	}
	type identity struct{ cluster, store string }
	seen := make(map[types.UID]identity)
	for _, a := range i.accounts {
		seen[a.account.UID] = identity{a.info.GeneratedClusterId, a.storeID}
	}
	for _, a := range other.accounts {
		if seen[a.account.UID] != (identity{a.info.GeneratedClusterId, a.storeID}) || a.account.Annotations[pmauthorization.CreatorPublishedAnnotation] != "true" {
			return false
		}
	}
	return true
}

var authorizationWriters = []string{
	"iam-service", "account-operator", "pm-openfga-operator",
	"pm-openfga-operator-controller", "pm-openfga-operator-initializer",
	"pm-openfga-operator-generator", "pm-openfga-operator-system", "pm-openfga-operator-terminator",
}

func (e *Env) requireStoppedWriters(ctx context.Context) error {
	stopped, status, err := e.writersReconciled(ctx, true)
	if err != nil {
		return err
	}
	if !stopped {
		return fmt.Errorf("authorization writers must remain stopped: %s", status)
	}
	return nil
}

func (e *Env) checkAuthorizationWriters(ctx context.Context) (bool, string, error) {
	pods, err := e.kube.CoreV1().Pods(e.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, "", err
	}
	for _, name := range authorizationWriters {
		deployment, err := e.kube.AppsV1().Deployments(e.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return false, "", err
		}
		if err == nil && (ptr.Deref(deployment.Spec.Replicas, 1) != 0 || deployment.Status.ObservedGeneration < deployment.Generation || deployment.Status.Replicas > 0) {
			return false, "waiting for " + name + " to scale down", nil
		}
		selector := labels.Nothing()
		if err == nil && deployment.Spec.Selector != nil {
			selector, err = metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
			if err != nil {
				return false, "", err
			}
		}
		for _, pod := range pods.Items {
			if selector.Matches(labels.Set(pod.Labels)) || pod.Labels["app"] == name || pod.Labels["service"] == name {
				return false, "waiting for writer pod " + pod.Name + " to exit", nil
			}
		}
	}
	return true, "", nil
}

// Forward to a local ephemeral port so no public OpenFGA endpoint is needed.
func (e *Env) importOpenFGARoles(ctx context.Context, inventory *authorizationInventory) error {
	pods, err := e.kube.CoreV1().Pods(e.Namespace).List(ctx, metav1.ListOptions{LabelSelector: openfgaSelector, FieldSelector: "status.phase=Running"})
	if err != nil {
		return err
	}
	if len(pods.Items) == 0 {
		return fmt.Errorf("no running OpenFGA pod in %s", e.Namespace)
	}
	url := e.kube.CoreV1().RESTClient().Post().Namespace(e.Namespace).Resource("pods").Name(pods.Items[0].Name).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(e.config)
	if err != nil {
		return err
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	forwarder, err := portforward.NewOnAddressesWithContext(ctx, dialer, []string{"127.0.0.1"}, []string{"0:8081"}, ready, io.Discard, e.out)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- forwarder.ForwardPorts() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return fmt.Errorf("starting OpenFGA port forward: %w", err)
	case <-ready:
	}
	ports, err := forwarder.GetPorts()
	if err != nil {
		return err
	}
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", ports[0].Local), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	return inventory.importRoles(ctx, fga.NewOpenFGAServiceClient(conn))
}

func resumeAuthorization(ctx context.Context, e *Env) error {
	instance, err := e.dynamic.Resource(platformMeshGVR).Namespace(e.Namespace).Get(ctx, platformMesh, metav1.GetOptions{})
	if err != nil {
		return err
	}
	backend, _, err := unstructured.NestedString(instance.Object, "status", "authorization", "backend")
	if err != nil {
		return err
	}
	if backend != "" && instance.GetAnnotations()[pmauthorization.MigratedBackendAnnotation] == "" {
		return e.waitWriters(ctx, false)
	}
	if backend == "" || backend != instance.GetAnnotations()[pmauthorization.MigratedBackendAnnotation] {
		return fmt.Errorf("waiting for the upgraded installation to adopt the migrated authorization backend")
	}
	deployments := e.kube.AppsV1().Deployments(e.Namespace)
	controller, err := deployments.Get(ctx, "authorization-controller", metav1.GetOptions{})
	if err != nil {
		return err
	}
	if controller.Status.ObservedGeneration < controller.Generation || controller.Status.AvailableReplicas == 0 || controller.Status.UpdatedReplicas < controller.Status.Replicas {
		return fmt.Errorf("authorization controller is not yet available")
	}
	if err := e.verifyPrepared(ctx, instance); err != nil {
		return err
	}
	if err := e.requireStoppedWriters(ctx); err != nil {
		return err
	}
	return e.step("Resuming authorization writers", func() error { return e.releaseWriters(ctx, instance) })
}

func (e *Env) workspaceClients(ctx context.Context) (func(string) (ctrlruntimeclient.Client, error), error) {
	secret, err := e.kube.CoreV1().Secrets(e.Namespace).Get(ctx, "kubeconfig-kcp-admin", metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	raw, err := clientcmd.Load(secret.Data["kubeconfig"])
	if err != nil {
		return nil, err
	}
	cfg, err := clientcmd.NewNonInteractiveClientConfig(*raw, "base", &clientcmd.ConfigOverrides{}, nil).ClientConfig()
	if err != nil {
		return nil, err
	}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, pmcorev1alpha1.AddToScheme, pmopenfgav1alpha1.AddToScheme, kcptenancyv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	clientFor := func(path string) (ctrlruntimeclient.Client, error) {
		scoped, err := kcpconfig.ForWorkspace(cfg, path)
		if err != nil {
			return nil, err
		}
		return ctrlruntimeclient.New(scoped, ctrlruntimeclient.Options{Scheme: scheme})
	}

	return clientFor, nil
}

func (e *Env) verifyPrepared(ctx context.Context, instance *unstructured.Unstructured) error {
	if err := e.requireStoppedWriters(ctx); err != nil {
		return err
	}
	backend := instance.GetAnnotations()[pmauthorization.MigratedBackendAnnotation]
	return e.step("Verifying migrated workspace identities and role assignments", func() error {
		clientFor, err := e.workspaceClients(ctx)
		if err != nil {
			return err
		}
		orgs, err := clientFor("root:orgs")
		if err != nil {
			return err
		}
		inventory := authorizationInventory{orgs: orgs, readOnly: true}
		if err := inventory.collect(ctx, clientFor, orgs, backend == string(pmauthorization.BackendOpenFGA), migrationOrganization{}); err != nil {
			return err
		}
		state, err := inventory.snapshot(ctx, instance, backend)
		if err != nil {
			return err
		}
		return e.verifyState(state)
	})
}
