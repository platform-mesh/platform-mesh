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

package ownership

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

type ownerKey struct{}

var fences sync.Map

func Fence(uid types.UID) func() {
	value, _ := fences.LoadOrStore(uid, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func fenceOwner(ctx context.Context) func() {
	owner := OwnerFromContext(ctx)
	if owner == nil {
		return func() {}
	}
	return Fence(owner.UID)
}

type ownerContext struct {
	pm      *pmcorev1alpha1.PlatformMesh
	runtime ctrlruntimeclient.Client
	output  bool
}

func OutputContext(ctx context.Context) context.Context {
	owner, ok := ctx.Value(ownerKey{}).(*ownerContext)
	if !ok {
		return ctx
	}
	next := *owner
	next.output = true
	return context.WithValue(ctx, ownerKey{}, &next)
}

func MarkOutput(ctx context.Context, obj ctrlruntimeclient.Object) {
	pm := OwnerFromContext(ctx)
	if pm == nil {
		return
	}
	labels := maps.Clone(obj.GetLabels())
	if labels == nil {
		labels = map[string]string{}
	}
	labels[UIDLabel] = string(pm.UID)
	obj.SetLabels(labels)
}

func WithOwner(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh, runtimeClient ctrlruntimeclient.Client) context.Context {
	if pm == nil || pm.UID == "" {
		return ctx
	}
	if existing, ok := ctx.Value(ownerKey{}).(*ownerContext); ok && existing.pm.UID == pm.UID {
		return ctx
	}
	return context.WithValue(ctx, ownerKey{}, &ownerContext{pm: pm.DeepCopy(), runtime: UnwrapClient(runtimeClient)})
}

func OwnerFromContext(ctx context.Context) *pmcorev1alpha1.PlatformMesh {
	if owner, ok := ctx.Value(ownerKey{}).(*ownerContext); ok {
		return owner.pm.DeepCopy()
	}
	return nil
}

type trackingClient struct {
	ctrlruntimeclient.Client
	target    string
	workspace string
}

func WrapClient(cl ctrlruntimeclient.Client, target, workspace string) ctrlruntimeclient.Client {
	if tracked, ok := cl.(*trackingClient); ok && tracked.target == target && tracked.workspace == workspace {
		return cl
	}
	return &trackingClient{Client: UnwrapClient(cl), target: target, workspace: workspace}
}

func UnwrapClient(cl ctrlruntimeclient.Client) ctrlruntimeclient.Client {
	for {
		tracked, ok := cl.(*trackingClient)
		if !ok {
			return cl
		}
		cl = tracked.Client
	}
}

func legacyManaged(obj ctrlruntimeclient.Object) bool {
	if obj.GetLabels()["core.platform-mesh.io/operator-created"] == "true" {
		return true
	}
	switch obj.(type) {
	case *corev1.Secret, *corev1.Namespace:
		return false
	}
	if obj.GetObjectKind().GroupVersionKind().Kind == "Secret" || obj.GetObjectKind().GroupVersionKind().Kind == "Namespace" {
		return false
	}
	if obj.GetAnnotations()["meta.helm.sh/release-name"] != "" || len(obj.GetOwnerReferences()) != 0 {
		return false
	}
	for _, field := range obj.GetManagedFields() {
		switch field.Manager {
		case "platform-mesh-deployment", "platform-mesh-kcp-setup", "platform-mesh-operator", "platform-mesh-resource":
			return true
		}
	}
	return false
}

func (cl *trackingClient) prepare(ctx context.Context, obj ctrlruntimeclient.Object) (*ownerContext, *Entry, error) {
	owner, _ := ctx.Value(ownerKey{}).(*ownerContext)
	if owner == nil {
		return nil, nil, nil
	}
	if obj.GetName() == "" {
		return nil, nil, fmt.Errorf("tracked resources require an explicit name")
	}
	gvk, err := cl.GroupVersionKindFor(obj)
	if err != nil {
		return nil, nil, err
	}
	if gvk == pmcorev1alpha1.SchemeGroupVersion.WithKind("PlatformMesh") || (cl.target == "runtime" && gvk.Kind == "ConfigMap" && ctrlruntimeclient.ObjectKeyFromObject(obj) == Key(owner.pm)) {
		return nil, nil, nil
	}
	if !owner.pm.DeletionTimestamp.IsZero() {
		return nil, nil, fmt.Errorf("cannot provision resources for deleting PlatformMesh %s/%s", owner.pm.Namespace, owner.pm.Name)
	}
	current := &pmcorev1alpha1.PlatformMesh{}
	if err := owner.runtime.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(owner.pm), current); err != nil {
		return nil, nil, fmt.Errorf("check PlatformMesh before provisioning: %w", err)
	}
	if current.UID != owner.pm.UID || !current.DeletionTimestamp.IsZero() {
		return nil, nil, fmt.Errorf("PlatformMesh is deleting or has been replaced")
	}
	live := obj.DeepCopyObject().(ctrlruntimeclient.Object)
	err = cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), live)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, nil, err
	}
	exists := err == nil
	entry := &Entry{Target: cl.target, Workspace: cl.workspace, APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind, Namespace: obj.GetNamespace(), Name: obj.GetName()}
	entry.Phase = obj.GetAnnotations()["core.platform-mesh.io/cleanup-phase"]
	if exists {
		uid := live.GetLabels()[UIDLabel]
		if uid != "" && uid != string(owner.pm.UID) {
			return nil, nil, fmt.Errorf("%s %s/%s belongs to another PlatformMesh", gvk.Kind, obj.GetNamespace(), obj.GetName())
		}
		for _, ref := range live.GetOwnerReferences() {
			if ref.Kind == "PlatformMesh" && ref.UID != owner.pm.UID {
				return nil, nil, fmt.Errorf("%s %s/%s has another PlatformMesh owner", gvk.Kind, obj.GetNamespace(), obj.GetName())
			}
		}
		inventory, err := Load(ctx, owner.runtime, owner.pm)
		if err != nil {
			return nil, nil, err
		}
		if !owner.output && slices.ContainsFunc(inventory.Preserved, func(existing Entry) bool { return sameIdentity(existing, *entry) }) {
			return nil, nil, nil
		}
		if owner.output && uid == "" && (live.GetAnnotations()["meta.helm.sh/release-name"] != "" || len(live.GetOwnerReferences()) != 0) {
			return nil, nil, fmt.Errorf("generated output has an external owner; refusing adoption")
		}
		if uid == "" && !owner.output && !legacyManaged(live) {
			entry.UID = live.GetUID()
			return nil, nil, preserve(ctx, owner.runtime, owner.pm, *entry)
		}
	}
	if exists {
		entry.UID = live.GetUID()
	}
	var recordErr error
	if exists {
		recordErr = Record(ctx, owner.runtime, owner.pm, *entry)
	} else {
		recordErr = beginCreation(ctx, owner.runtime, owner.pm, *entry)
	}
	if recordErr != nil {
		return nil, nil, recordErr
	}
	labels := maps.Clone(live.GetLabels())
	if !exists {
		labels = nil
	}
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, obj.GetLabels())
	labels[UIDLabel] = string(owner.pm.UID)
	obj.SetLabels(labels)
	annotations := maps.Clone(live.GetAnnotations())
	if !exists {
		annotations = nil
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	maps.Copy(annotations, obj.GetAnnotations())
	annotations[NameAnnotation] = owner.pm.Name
	annotations[NamespaceAnnotation] = owner.pm.Namespace
	obj.SetAnnotations(annotations)
	// Foreground garbage collection must not remove controllers before ordered teardown.
	refs := slices.Clone(live.GetOwnerReferences())
	if !exists {
		refs = nil
	}
	for _, desired := range obj.GetOwnerReferences() {
		if !slices.ContainsFunc(refs, func(ref metav1.OwnerReference) bool { return ref.UID == desired.UID }) {
			refs = append(refs, desired)
		}
	}
	obj.SetOwnerReferences(slices.DeleteFunc(refs, func(ref metav1.OwnerReference) bool { return ref.Kind == "PlatformMesh" && ref.UID == owner.pm.UID }))
	return owner, entry, nil
}

func (cl *trackingClient) finish(ctx context.Context, obj ctrlruntimeclient.Object, owner *ownerContext, entry *Entry) error {
	if owner == nil {
		return nil
	}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), obj); err != nil {
		return err
	}
	if obj.GetLabels()[UIDLabel] != string(owner.pm.UID) {
		return fmt.Errorf("tracked resource %s %s/%s lost ownership", entry.Kind, entry.Namespace, entry.Name)
	}
	entry.UID = obj.GetUID()
	return Record(ctx, owner.runtime, owner.pm, *entry)
}

func (cl *trackingClient) Create(ctx context.Context, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
	unlock := fenceOwner(ctx)
	defer unlock()
	owner, entry, err := cl.prepare(ctx, obj)
	if err != nil {
		return err
	}
	if err := cl.Client.Create(ctx, obj, opts...); err != nil {
		return err
	}
	return cl.finish(ctx, obj, owner, entry)
}

func (cl *trackingClient) Update(ctx context.Context, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.UpdateOption) error {
	unlock := fenceOwner(ctx)
	defer unlock()
	owner, entry, err := cl.prepare(ctx, obj)
	if err != nil {
		return err
	}
	if err := cl.Client.Update(ctx, obj, opts...); err != nil {
		return err
	}
	return cl.finish(ctx, obj, owner, entry)
}

func (cl *trackingClient) Patch(ctx context.Context, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
	unlock := fenceOwner(ctx)
	defer unlock()
	owner, entry, err := cl.prepare(ctx, obj)
	if err != nil {
		return err
	}
	if owner != nil && patch.Type() != types.ApplyPatchType {
		data, err := patch.Data(obj)
		if err != nil {
			return err
		}
		metadata := map[string]any{"labels": obj.GetLabels(), "annotations": obj.GetAnnotations(), "ownerReferences": obj.GetOwnerReferences()}
		var body any
		if patch.Type() == types.JSONPatchType {
			var ops []map[string]any
			if err := json.Unmarshal(data, &ops); err != nil {
				return err
			}
			for key, value := range metadata {
				ops = append(ops, map[string]any{"op": "add", "path": "/metadata/" + key, "value": value})
			}
			body = ops
		} else {
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				return err
			}
			meta, _ := fields["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
			}
			maps.Copy(meta, metadata)
			fields["metadata"] = meta
			body = fields
		}
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
		patch = ctrlruntimeclient.RawPatch(patch.Type(), data)
	}
	if err := cl.Client.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	return cl.finish(ctx, obj, owner, entry)
}

func (cl *trackingClient) Apply(ctx context.Context, config runtime.ApplyConfiguration, opts ...ctrlruntimeclient.ApplyOption) error {
	unlock := fenceOwner(ctx)
	defer unlock()
	if OwnerFromContext(ctx) == nil {
		return cl.Client.Apply(ctx, config, opts...)
	}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	obj := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &obj.Object); err != nil {
		return err
	}
	owner, entry, err := cl.prepare(ctx, obj)
	if err != nil {
		return err
	}
	if err := cl.Client.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(obj), opts...); err != nil {
		return err
	}
	return cl.finish(ctx, obj, owner, entry)
}
