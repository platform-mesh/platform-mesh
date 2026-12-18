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

// Package wait holds the conditions tests wait for: the waits, which take a
// test and fail it on a timeout, and the checks they are made of (check.go),
// which look once.
package wait

import (
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

const (
	// Timeout is the default for the helpers below.
	Timeout = 60 * time.Second
	// Tick is the default poll interval.
	Tick = 200 * time.Millisecond
)

// Eventually fails t unless cond returns true within timeout, polling every
// tick and logging the reason when it changes. Unlike require.Eventually,
// cond runs in the calling goroutine, so nothing logs to t after the test
// ended; when t's context is done, polling stops without touching t.
func Eventually(t testing.TB, cond func() (bool, string), timeout, tick time.Duration, msg string, args ...any) {
	t.Helper()
	ctx := t.Context()
	deadline := time.Now().Add(timeout)
	start := time.Now()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()

	var last string
	for {
		select {
		case <-ctx.Done():
			// The test is over; t must not be used any more.
			runtime.Goexit()
		default:
		}
		ok, reason := cond()
		if ok {
			if reason != "" && last != "" {
				t.Logf("Condition became true: %s", reason)
			}
			return
		}
		if reason != "" && reason != last && time.Since(start) > timeout/5 {
			last = reason
			t.Logf("Waiting for condition, but got: %s", reason)
		}
		if time.Now().After(deadline) {
			if reason != "" {
				t.Fatalf("%s: condition not met within %s, last: %s", fmt.Sprintf(msg, args...), timeout, reason)
			}
			t.Fatalf("%s: condition not met within %s", fmt.Sprintf(msg, args...), timeout)
		}
		select {
		case <-ctx.Done():
			runtime.Goexit()
		case <-ticker.C:
		}
	}
}

// Until is Eventually for a cond returning only bool.
func Until(t testing.TB, cond func() bool, timeout, tick time.Duration, msg string, args ...any) {
	t.Helper()
	Eventually(t, func() (bool, string) { return cond(), "" }, timeout, tick, msg, args...)
}

// For calls get until it returns no error, and returns what it got. It is
// for a get made of checks: an error wrapping ErrNotReady is waited out,
// any other error fails t at once.
func For[T any](t testing.TB, timeout, tick time.Duration, msg string, get func() (T, error)) T {
	t.Helper()
	var obj T
	Eventually(t, func() (bool, string) {
		var err error
		obj, err = get()
		if err == nil {
			return true, ""
		}
		if !errors.Is(err, ErrNotReady) {
			t.Fatalf("%s: %v", msg, err)
		}
		return false, err.Error()
	}, timeout, tick, "%s", msg)
	return obj
}

// WorkspaceReady waits until the Workspace name in cl's workspace is Ready.
func WorkspaceReady(t testing.TB, cl ctrlruntimeclient.Client, name string) {
	t.Helper()
	WorkspaceReadyWithin(t, cl, name, Timeout, Tick)
}

// WorkspaceReadyWithin is WorkspaceReady with a timeout and tick of the
// caller's, for a workspace whose initializers take their time.
func WorkspaceReadyWithin(t testing.TB, cl ctrlruntimeclient.Client, name string, timeout, tick time.Duration) {
	t.Helper()
	Eventually(t, func() (bool, string) {
		if err := CheckWorkspaceReady(t.Context(), cl, name); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, timeout, tick, "workspace %s should be Ready", name)
}

// APIBindingBound waits until the APIBinding name in cl's workspace is Bound.
func APIBindingBound(t testing.TB, cl ctrlruntimeclient.Client, name string) {
	t.Helper()
	Eventually(t, func() (bool, string) {
		if err := CheckAPIBindingBound(t.Context(), cl, name); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, Timeout, Tick, "APIBinding %s should be Bound", name)
}

// BindingsSynced waits until cl's workspace binds what the APIBindingRules
// ask of it, with nothing in flight (see CheckBindingsSynced): the binding
// that enrols it and the binding of each of exports, names of APIExports, is
// named after its export, managed and Bound, and no APIBinding is on its way
// out. It returns the APIBindings of the workspace by name. A test that
// relies on the APIBindings of a workspace waits for this: the required ones
// are bound when the workspace becomes Ready, the others and the names
// follow.
func BindingsSynced(t testing.TB, cl ctrlruntimeclient.Client, exports ...string) map[string]*kcpapisv1alpha2.APIBinding {
	t.Helper()
	var bindings map[string]*kcpapisv1alpha2.APIBinding
	Eventually(t, func() (bool, string) {
		var err error
		// Any error is waited out: the front-proxy learns about a new
		// workspace a moment after it is Ready.
		if bindings, err = CheckBindingsSynced(t.Context(), cl, exports...); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, Timeout, Tick, "the workspace should bind %v", append([]string{pmcorev1alpha1.BindingsExportName}, exports...))
	return bindings
}

// CRDEstablished waits until the CustomResourceDefinition name in cl's
// workspace is Established.
func CRDEstablished(t testing.TB, cl ctrlruntimeclient.Client, name string) {
	t.Helper()
	Eventually(t, func() (bool, string) {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, crd); err != nil {
			return false, fmt.Sprintf("getting CRD: %v", err)
		}
		for _, cond := range crd.Status.Conditions {
			if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
				return true, ""
			}
		}
		return false, fmt.Sprintf("not established:\n%s", toYAML(crd.Status.Conditions))
	}, Timeout, Tick, "CRD %s should be Established", name)
}

// EndpointSliceServed waits until the APIExportEndpointSlice name in cl's
// workspace lists an endpoint URL (kcp lists none for an unbound export).
func EndpointSliceServed(t testing.TB, cl ctrlruntimeclient.Client, name string) {
	t.Helper()
	Eventually(t, func() (bool, string) {
		slice := &kcpapisv1alpha1.APIExportEndpointSlice{}
		if err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, slice); err != nil {
			return false, fmt.Sprintf("getting APIExportEndpointSlice: %v", err)
		}
		if len(slice.Status.APIExportEndpoints) == 0 || slice.Status.APIExportEndpoints[0].URL == "" {
			return false, fmt.Sprintf("no endpoint URLs:\n%s", toYAML(slice.Status))
		}
		return true, ""
	}, Timeout, Tick, "APIExportEndpointSlice %s should have an endpoint URL", name)
}

func toYAML(v any) string {
	data, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return string(data)
}
