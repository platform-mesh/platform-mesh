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

package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kcp-dev/logicalcluster/v3"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Removal is an object an earlier release applied that the manifest tree no
// longer holds. Applying a tree only creates and updates, so what a release
// drops stays behind unless it is listed as a Removal. The lists of removals
// only grow: an installation keeps what any earlier release left behind, so
// an entry is never taken out.
type Removal struct {
	APIVersion string
	Kind       string
	// Workspace is the path of the workspace that holds the object.
	Workspace string
	// Namespace is empty for a cluster-scoped object.
	Namespace string
	Name      string
	// KeepWhileTypeOf are paths of workspaces whose WorkspaceType the object
	// may be. The object is kept while any of them is of it: kcp admits no
	// child workspace in a workspace whose type is gone, and the type of a
	// Workspace cannot be changed.
	KeepWhileTypeOf []string
}

func (r Removal) String() string {
	name := r.Name
	if r.Namespace != "" {
		name = r.Namespace + "/" + name
	}
	return fmt.Sprintf("%s %s in %s", r.Kind, name, r.Workspace)
}

// Remove deletes the objects of removals that exist. An object whose API is
// not served, or that is gone, is fine. A removal that fails does not stop
// the others; their errors are returned together.
func Remove(ctx context.Context, removals []Removal, o ApplyOptions) error {
	log := o.log()
	var errs []error
	for _, r := range removals {
		used, err := typeInUse(ctx, r, o)
		if err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", r, err))
			continue
		}
		if used != "" {
			log.V(1).Info("Keeping removed object, a workspace is of its type", "object", r.String(), "workspace", used)
			continue
		}

		cl, err := o.ClientFor(r.Workspace)
		if err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", r, err))
			continue
		}
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(schema.FromAPIVersionAndKind(r.APIVersion, r.Kind))
		obj.SetNamespace(r.Namespace)
		obj.SetName(r.Name)
		err = cl.Delete(ctx, obj)
		switch {
		case err == nil:
			log.Info("Deleted object the manifests no longer hold", "object", r.String())
		case apierrors.IsNotFound(err), meta.IsNoMatchError(err):
		default:
			errs = append(errs, fmt.Errorf("removing %s: %w", r, err))
		}
	}
	return errors.Join(errs...)
}

// typeInUse returns the first workspace of r.KeepWhileTypeOf that is of the
// WorkspaceType r, or "".
func typeInUse(ctx context.Context, r Removal, o ApplyOptions) (string, error) {
	for _, path := range r.KeepWhileTypeOf {
		parent, name := logicalcluster.NewPath(path).Split()
		cl, err := o.ClientFor(parent.String())
		if err != nil {
			return "", err
		}
		ws := &kcptenancyv1alpha1.Workspace{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return "", fmt.Errorf("getting Workspace %s: %w", path, err)
		}
		if t := ws.Spec.Type; t != nil && string(t.Name) == r.Name && t.Path == r.Workspace {
			return path, nil
		}
	}
	return "", nil
}

// SupersededSchemas selects the APIResourceSchemas of a workspace that new
// versions replaced. A schema's name carries its version
// ("v261111-f39e9489.stores.core.platform-mesh.io"), so every change to an
// API leaves the previous schema behind once its APIExport moved on.
type SupersededSchemas struct {
	// Workspace is the path of the workspace with the schemas and exports.
	Workspace string
	// Name matches the schemas that may be removed; others are left alone.
	Name *regexp.Regexp
}

var (
	apiResourceSchemaListGVK = schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha1", Kind: "APIResourceSchemaList"}
	apiExportListGVK         = schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIExportList"}
)

// RemoveSupersededSchemas deletes the schemas of s that a newer version of
// the same resource replaced (see SupersededSchemaNames).
func RemoveSupersededSchemas(ctx context.Context, s SupersededSchemas, o ApplyOptions) error {
	log := o.log()
	cl, err := o.ClientFor(s.Workspace)
	if err != nil {
		return err
	}
	names, err := SupersededSchemaNames(ctx, s, cl)
	if err != nil {
		return err
	}

	var errs []error
	for _, name := range names {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(apiResourceSchemaListGVK.GroupVersion().WithKind("APIResourceSchema"))
		obj.SetName(name)
		if err := cl.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing APIResourceSchema %s in %s: %w", name, s.Workspace, err))
			continue
		}
		log.Info("Deleted APIResourceSchema no APIExport serves", "workspace", s.Workspace, "name", name)
	}
	return errors.Join(errs...)
}

// SupersededSchemaNames returns the names of the schemas of s that a newer
// version of the same resource replaced: no APIExport in s.Workspace serves
// them, an APIExport serves another version of their resource, and they
// were created before that version. So a schema is kept while an export
// serves it, a new schema is kept until its export moves on to it (a
// component applies its schemas and its export one after the other), and a
// schema whose resource no export serves at all is left alone. cl is a
// client for s.Workspace.
func SupersededSchemaNames(ctx context.Context, s SupersededSchemas, cl ctrlruntimeclient.Client) ([]string, error) {
	exports := &unstructured.UnstructuredList{}
	exports.SetGroupVersionKind(apiExportListGVK)
	if err := cl.List(ctx, exports); err != nil {
		return nil, fmt.Errorf("listing APIExports in %s: %w", s.Workspace, err)
	}
	served := map[string]bool{}
	for _, export := range exports.Items {
		resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		for _, r := range resources {
			if m, ok := r.(map[string]any); ok {
				if name, ok := m["schema"].(string); ok {
					served[name] = true
				}
			}
		}
	}

	schemas := &unstructured.UnstructuredList{}
	schemas.SetGroupVersionKind(apiResourceSchemaListGVK)
	if err := cl.List(ctx, schemas); err != nil {
		return nil, fmt.Errorf("listing APIResourceSchemas in %s: %w", s.Workspace, err)
	}
	// The creation time of the served version of every resource, by the
	// name without the version.
	servedSince := map[string]metav1.Time{}
	for _, obj := range schemas.Items {
		if served[obj.GetName()] {
			servedSince[schemaResource(obj.GetName())] = obj.GetCreationTimestamp()
		}
	}

	var names []string
	for _, obj := range schemas.Items {
		if !s.Name.MatchString(obj.GetName()) || served[obj.GetName()] {
			continue
		}
		since, ok := servedSince[schemaResource(obj.GetName())]
		created := obj.GetCreationTimestamp()
		if !ok || !created.Before(&since) {
			continue
		}
		names = append(names, obj.GetName())
	}
	return names, nil
}

// schemaResource returns the name of a schema without its version:
// "stores.core.platform-mesh.io" for "v261111-f39e9489.stores.core.platform-mesh.io".
func schemaResource(name string) string {
	_, resource, _ := strings.Cut(name, ".")
	return resource
}
