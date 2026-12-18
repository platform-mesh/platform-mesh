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

package subroutines

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testNamespace = "platform-mesh-system"
	oldRelease    = "26.11.2"
	newRelease    = "26.12.0"
)

// ocmResource builds an OCM Resource as the OCM controller reports it:
// resolved for its current generation and with the given release fence.
func ocmResource(name string, meta map[string]string, version, fence string) *unstructured.Unstructured {
	res := &unstructured.Unstructured{}
	res.SetGroupVersionKind(ocmResourceGVK)
	res.SetNamespace(testNamespace)
	res.SetName(name)
	res.SetGeneration(2)
	res.SetAnnotations(meta)
	res.Object["status"] = map[string]any{
		"observedGeneration": int64(2),
		"conditions":         []any{map[string]any{"type": "Ready", "status": "True"}},
		"resource": map[string]any{
			"version": version,
			"access": map[string]any{
				"imageReference": "http://registry:5000/platform-mesh/charts/" + name + ":" + version,
			},
		},
		"additional": map[string]any{ReleaseFenceField: fence},
	}
	return res
}

func chartResource(release, version, fence string) *unstructured.Unstructured {
	return ocmResource(release+"-chart", map[string]string{"artifact": "chart", "repo": "oci"}, version, fence)
}

func imageResource(release, version, fence string) *unstructured.Unstructured {
	res := ocmResource(release+"-image", map[string]string{"artifact": "image", "repo": "oci", "for": release}, version, fence)
	additional := res.Object["status"].(map[string]any)["additional"].(map[string]any)
	additional["registry"] = "registry:5000"
	additional["repository"] = "platform-mesh/" + release
	return res
}

// renderedHelmRelease is a HelmRelease as gotemplates/components/infra renders it.
func renderedHelmRelease(name string) *unstructured.Unstructured {
	hr := &unstructured.Unstructured{}
	hr.SetAPIVersion("helm.toolkit.fluxcd.io/v2")
	hr.SetKind("HelmRelease")
	hr.SetNamespace(testNamespace)
	hr.SetName(name)
	hr.Object["spec"] = map[string]any{
		"chartRef": map[string]any{"kind": "OCIRepository", "name": name, "namespace": testNamespace},
		"values":   map[string]any{"replicas": int64(1)},
	}
	return hr
}

func renderedKeys(objs ...*unstructured.Unstructured) map[string]struct{} {
	keys := map[string]struct{}{}
	for _, obj := range objs {
		keys[helmReleaseKey(obj.GetNamespace(), obj.GetName())] = struct{}{}
	}
	return keys
}

func TestImageValues(t *testing.T) {
	t.Parallel()
	withStatus := func(meta map[string]string, version string, additional map[string]any) *unstructured.Unstructured {
		res := ocmResource("svc-image", meta, version, newRelease)
		status := res.Object["status"].(map[string]any)
		status["additional"] = additional
		return res
	}
	values := func(t *testing.T, res *unstructured.Unstructured) map[string]string {
		t.Helper()
		got, err := ImageValues(res)
		require.NoError(t, err)
		out := map[string]string{}
		for _, v := range got {
			key := ""
			for i, p := range v.Path {
				if i > 0 {
					key += "."
				}
				key += p
			}
			out[key] = v.Value
		}
		return out
	}

	t.Run("tag only clears coordinates of an earlier image", func(t *testing.T) {
		t.Parallel()
		got := values(t, withStatus(nil, "1.2.3", nil))
		assert.Equal(t, map[string]string{"image.tag": "1.2.3", "image.registry": "", "image.repository": "", "image.digest": ""}, got)
	})
	t.Run("localized coordinates with digest", func(t *testing.T) {
		t.Parallel()
		got := values(t, withStatus(nil, "1.2.3", map[string]any{"registry": "reg", "repository": "pm/svc", "digest": "sha256:abc", "tag": "1.2.3-l"}))
		assert.Equal(t, map[string]string{"image.tag": "1.2.3-l", "image.registry": "reg", "image.repository": "pm/svc", "image.digest": "sha256:abc"}, got)
	})
	t.Run("custom path and version path", func(t *testing.T) {
		t.Parallel()
		res := withStatus(map[string]string{"path": "kcp.image.tag", "version-path": "spec.imageVersion"}, "ignored", nil)
		require.NoError(t, unstructured.SetNestedField(res.Object, "4.5.6", "spec", "imageVersion"))
		got := values(t, res)
		assert.Equal(t, "4.5.6", got["kcp.image.tag"])
		assert.Contains(t, got, "kcp.image.registry")
	})
	t.Run("combined reference folds registry into repository", func(t *testing.T) {
		t.Parallel()
		got := values(t, withStatus(map[string]string{"image-ref": "combined"}, "1.0.0", map[string]any{"registry": "reg", "repository": "pm/svc", "digest": "sha256:abc"}))
		assert.Equal(t, map[string]string{"image.tag": "1.0.0", "image.repository": "reg/pm/svc", "image.registry": "", "image.digest": ""}, got)
	})
	t.Run("path leaf that is a coordinate sets the tag alone", func(t *testing.T) {
		t.Parallel()
		got := values(t, withStatus(map[string]string{"path": "image.repository"}, "1.0.0", map[string]any{"registry": "reg", "repository": "pm/svc"}))
		assert.Equal(t, map[string]string{"image.repository": "1.0.0"}, got)
	})
	t.Run("no version", func(t *testing.T) {
		t.Parallel()
		_, err := ImageValues(withStatus(nil, "", nil))
		require.Error(t, err)
	})
}

func TestResourceTarget(t *testing.T) {
	t.Parallel()
	for title, cas := range map[string]struct {
		name, forVal, wantName, wantNamespace string
	}{
		"image suffix":       {name: "iam-service-image", wantName: "iam-service", wantNamespace: testNamespace},
		"chart suffix":       {name: "iam-service-chart", wantName: "iam-service", wantNamespace: testNamespace},
		"no suffix":          {name: "cert-manager", wantName: "cert-manager", wantNamespace: testNamespace},
		"for name":           {name: "keycloak-image", forVal: "infra", wantName: "infra", wantNamespace: testNamespace},
		"for namespace/name": {name: "x-image", forVal: "other/target", wantName: "target", wantNamespace: "other"},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			res := &unstructured.Unstructured{}
			res.SetNamespace(testNamespace)
			res.SetName(cas.name)
			if cas.forVal != "" {
				res.SetLabels(map[string]string{"for": cas.forVal})
			}
			name, namespace := ResourceTarget(res)
			assert.Equal(t, cas.wantName, name)
			assert.Equal(t, cas.wantNamespace, namespace)
		})
	}
}

func TestPinnedOCIRepositoryName(t *testing.T) {
	t.Parallel()
	a, err := PinnedOCIRepositoryName("iam-service", chartResource("iam-service", oldRelease, oldRelease))
	require.NoError(t, err)
	again, err := PinnedOCIRepositoryName("iam-service", chartResource("iam-service", oldRelease, newRelease))
	require.NoError(t, err)
	b, err := PinnedOCIRepositoryName("iam-service", chartResource("iam-service", newRelease, newRelease))
	require.NoError(t, err)

	assert.Equal(t, a, again, "the name depends on the chart, not on the fence")
	assert.NotEqual(t, a, b, "every chart version gets its own OCIRepository")
	assert.Regexp(t, `^iam-service-[0-9a-f]{10}$`, a)

	_, err = PinnedOCIRepositoryName("iam-service", ocmResource("iam-service-chart", nil, "", newRelease))
	require.Error(t, err)
}

func TestStampReleaseFence(t *testing.T) {
	t.Parallel()
	res := &unstructured.Unstructured{}
	res.SetGroupVersionKind(ocmResourceGVK)
	require.NoError(t, stampReleaseFence(res, newRelease))
	fence, _, _ := unstructured.NestedString(res.Object, "spec", "additionalStatusFields", ReleaseFenceField)
	assert.Equal(t, "'"+newRelease+"'", fence, "a CEL string literal")

	other := renderedHelmRelease("iam-service")
	require.NoError(t, stampReleaseFence(other, newRelease))
	_, found, _ := unstructured.NestedFieldNoCopy(other.Object, "spec", "additionalStatusFields")
	assert.False(t, found, "only OCM Resources are stamped")
}

func TestTargetRelease(t *testing.T) {
	t.Parallel()
	inst := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace}}
	inst.Spec.OCM = &pmcorev1alpha1.OCMConfig{Component: &pmcorev1alpha1.ComponentConfig{Name: "platform-mesh"}}

	component := func(generation, observed int64, ready bool) *unstructured.Unstructured {
		c := &unstructured.Unstructured{}
		c.SetGroupVersionKind(ocmComponentGVK)
		c.SetNamespace(testNamespace)
		c.SetName("platform-mesh")
		c.SetGeneration(generation)
		status := "False"
		if ready {
			status = "True"
		}
		c.Object["status"] = map[string]any{
			"observedGeneration": observed,
			"conditions":         []any{map[string]any{"type": "Ready", "status": status}},
			"component":          map[string]any{"version": oldRelease},
		}
		return c
	}

	for title, cas := range map[string]struct {
		objs        []*unstructured.Unstructured
		wantRelease string
	}{
		"no Component yet":                {},
		"new semver not observed yet":     {objs: []*unstructured.Unstructured{component(3, 2, true)}},
		"not ready":                       {objs: []*unstructured.Unstructured{component(3, 3, false)}},
		"resolved for current generation": {objs: []*unstructured.Unstructured{component(3, 3, true)}, wantRelease: oldRelease},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			builder := fake.NewClientBuilder()
			for _, obj := range cas.objs {
				builder = builder.WithObjects(obj)
			}
			release, enabled, err := targetRelease(t.Context(), builder.Build(), inst)
			require.NoError(t, err)
			assert.True(t, enabled)
			assert.Equal(t, cas.wantRelease, release)
		})
	}

	t.Run("without OCM nothing is gated", func(t *testing.T) {
		t.Parallel()
		_, enabled, err := targetRelease(t.Context(), fake.NewClientBuilder().Build(), &pmcorev1alpha1.PlatformMesh{})
		require.NoError(t, err)
		assert.False(t, enabled)
	})
}

func TestRolloutGatePrepare(t *testing.T) {
	t.Parallel()

	newGate := func(t *testing.T, release string, resources ...*unstructured.Unstructured) *rolloutGate {
		t.Helper()
		builder := fake.NewClientBuilder()
		for _, res := range resources {
			builder = builder.WithObjects(res)
		}
		gate, err := newRolloutGate(t.Context(), builder.Build(), testNamespace, release, renderedKeys(resources...))
		require.NoError(t, err)
		return gate
	}

	t.Run("writes chart, image and release in one object", func(t *testing.T) {
		t.Parallel()
		chart := chartResource("iam-service", newRelease, newRelease)
		gate := newGate(t, newRelease, chart, imageResource("iam-service", "v2.0.0", newRelease))
		hr := renderedHelmRelease("iam-service")

		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		require.True(t, apply)

		pinned, err := PinnedOCIRepositoryName("iam-service", chart)
		require.NoError(t, err)
		chartRef, _, _ := unstructured.NestedString(hr.Object, "spec", "chartRef", "name")
		assert.Equal(t, pinned, chartRef)
		tag, _, _ := unstructured.NestedString(hr.Object, "spec", "values", "image", "tag")
		assert.Equal(t, "v2.0.0", tag)
		repository, _, _ := unstructured.NestedString(hr.Object, "spec", "values", "image", "repository")
		assert.Equal(t, "platform-mesh/iam-service", repository)
		replicas, _, _ := unstructured.NestedInt64(hr.Object, "spec", "values", "replicas")
		assert.EqualValues(t, 1, replicas, "rendered values are kept")
		assert.Equal(t, newRelease, hr.GetAnnotations()[ReleaseAnnotation])
		assert.Equal(t, pinned, gate.pinned[helmReleaseKey(testNamespace, "iam-service")])
		assert.Empty(t, gate.pending)
	})

	// The PR 904 failure: the new values met inputs still resolved for the old
	// release. Each stale input must hold the release back.
	for title, resources := range map[string][]*unstructured.Unstructured{
		"chart resolved for the previous release": {
			chartResource("iam-service", oldRelease, oldRelease),
			imageResource("iam-service", "v2.0.0", newRelease),
		},
		"image resolved for the previous release": {
			chartResource("iam-service", newRelease, newRelease),
			imageResource("iam-service", "v1.0.0", oldRelease),
		},
		"Resource not reconciled since the fence changed": func() []*unstructured.Unstructured {
			image := imageResource("iam-service", "v2.0.0", newRelease)
			image.SetGeneration(3)
			return []*unstructured.Unstructured{chartResource("iam-service", newRelease, newRelease), image}
		}(),
		"no chart Resource rendered": {
			imageResource("iam-service", "v2.0.0", newRelease),
		},
	} {
		t.Run("holds back: "+title, func(t *testing.T) {
			t.Parallel()
			gate := newGate(t, newRelease, resources...)
			hr := renderedHelmRelease("iam-service")
			apply, err := gate.prepare(hr)
			require.NoError(t, err)
			assert.False(t, apply)
			assert.Contains(t, gate.pending, helmReleaseKey(testNamespace, "iam-service"))
			assert.Contains(t, gate.pendingMessage(), "iam-service")
		})
	}

	t.Run("holds back everything without a resolved release", func(t *testing.T) {
		t.Parallel()
		gate := newGate(t, "", chartResource("iam-service", newRelease, newRelease))
		apply, err := gate.prepare(renderedHelmRelease("iam-service"))
		require.NoError(t, err)
		assert.False(t, apply)
	})

	t.Run("ignores Resources not rendered in this reconcile", func(t *testing.T) {
		t.Parallel()
		chart := chartResource("iam-service", newRelease, newRelease)
		leftover := imageResource("iam-service", "v0.9.0", oldRelease)
		leftover.SetName("removed-sidecar-image")
		c := fake.NewClientBuilder().WithObjects(chart, leftover).Build()
		gate, err := newRolloutGate(t.Context(), c, testNamespace, newRelease, renderedKeys(chart))
		require.NoError(t, err)
		apply, err := gate.prepare(renderedHelmRelease("iam-service"))
		require.NoError(t, err)
		assert.True(t, apply, "a Resource no release renders any more must not block forever")
	})

	t.Run("passes releases OCM does not feed", func(t *testing.T) {
		t.Parallel()
		gate := newGate(t, "")
		hr := renderedHelmRelease("custom")
		require.NoError(t, unstructured.SetNestedField(hr.Object, "GitRepository", "spec", "chartRef", "kind"))
		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		assert.True(t, apply, "even while the Component is unresolved")
		chartRef, _, _ := unstructured.NestedString(hr.Object, "spec", "chartRef", "name")
		assert.Equal(t, "custom", chartRef)
	})

	// A release whose chart source only a chart Resource creates must not be
	// applied pointing at a source nothing updates (for example a chart
	// Resource whose name does not match the HelmRelease).
	for kind, hr := range map[string]*unstructured.Unstructured{
		"OCIRepository": renderedHelmRelease("mismatched"),
		"HelmRepository": func() *unstructured.Unstructured {
			hr := renderedHelmRelease("mismatched")
			unstructured.RemoveNestedField(hr.Object, "spec", "chartRef")
			_ = unstructured.SetNestedField(hr.Object, "HelmRepository", "spec", "chart", "spec", "sourceRef", "kind")
			return hr
		}(),
	} {
		t.Run("holds back: no chart Resource for a "+kind+" chart", func(t *testing.T) {
			t.Parallel()
			gate := newGate(t, newRelease, chartResource("other-name", newRelease, newRelease))
			apply, err := gate.prepare(hr)
			require.NoError(t, err)
			assert.False(t, apply)
			assert.Equal(t, "no chart Resource feeds this release", gate.pending[helmReleaseKey(testNamespace, "mismatched")])
		})
	}

	t.Run("unsuspend on an image Resource still lifts an explicit suspend", func(t *testing.T) {
		t.Parallel()
		image := imageResource("iam-service", "v2.0.0", newRelease)
		annotations := image.GetAnnotations()
		annotations["unsuspend"] = "true"
		image.SetAnnotations(annotations)
		gate := newGate(t, newRelease, chartResource("iam-service", newRelease, newRelease), image)
		hr := renderedHelmRelease("iam-service")
		require.NoError(t, unstructured.SetNestedField(hr.Object, true, "spec", "suspend"))

		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		require.True(t, apply)
		suspend, _, _ := unstructured.NestedBool(hr.Object, "spec", "suspend")
		assert.False(t, suspend)
		require.Len(t, gate.warnings, 1)
		assert.Contains(t, gate.warnings[0], "deprecated")
	})

	t.Run("an explicit suspend without unsuspend is kept", func(t *testing.T) {
		t.Parallel()
		gate := newGate(t, newRelease, chartResource("iam-service", newRelease, newRelease), imageResource("iam-service", "v2.0.0", newRelease))
		hr := renderedHelmRelease("iam-service")
		require.NoError(t, unstructured.SetNestedField(hr.Object, true, "spec", "suspend"))

		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		require.True(t, apply)
		suspend, _, _ := unstructured.NestedBool(hr.Object, "spec", "suspend")
		assert.True(t, suspend)
		assert.Empty(t, gate.warnings)
	})

	// The apply forces ownership, so writing suspend: false would resume a
	// release someone suspended by hand (flux suspend).
	t.Run("no suspend is written when the template renders none", func(t *testing.T) {
		t.Parallel()
		gate := newGate(t, newRelease, chartResource("iam-service", newRelease, newRelease), imageResource("iam-service", "v2.0.0", newRelease))
		hr := renderedHelmRelease("iam-service")

		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		require.True(t, apply)
		_, found, _ := unstructured.NestedFieldNoCopy(hr.Object, "spec", "suspend")
		assert.False(t, found)
	})

	t.Run("helm repository charts get their version", func(t *testing.T) {
		t.Parallel()
		chart := chartResource("openfga", "0.2.30", newRelease)
		chart.SetAnnotations(map[string]string{"artifact": "chart", "repo": "helm"})
		gate := newGate(t, newRelease, chart)
		hr := renderedHelmRelease("openfga")
		unstructured.RemoveNestedField(hr.Object, "spec", "chartRef")
		require.NoError(t, unstructured.SetNestedField(hr.Object, "openfga", "spec", "chart", "spec", "chart"))
		apply, err := gate.prepare(hr)
		require.NoError(t, err)
		require.True(t, apply)
		version, _, _ := unstructured.NestedString(hr.Object, "spec", "chart", "spec", "version")
		assert.Equal(t, "0.2.30", version)
	})
}

func TestInfraManifestPostProcessSkipsHeldBackRelease(t *testing.T) {
	t.Parallel()
	gate, err := newRolloutGate(t.Context(), fake.NewClientBuilder().Build(), testNamespace, "", nil)
	require.NoError(t, err)
	rendered := map[string]struct{}{}
	sub := &DeploymentSubroutine{}
	postProcess := sub.infraManifestPostProcess(t.Context(), testLogger(t), rendered, gate)

	err = postProcess(t.Context(), renderedHelmRelease("iam-service"))
	assert.True(t, errors.Is(err, errSkipObject), "a held-back HelmRelease is not applied")
	assert.Contains(t, rendered, helmReleaseKey(testNamespace, "iam-service"), "and still counts as rendered, so it is not pruned")
}

func TestPruneChartRepositories(t *testing.T) {
	t.Parallel()
	repo := func(name string, labels map[string]string) *unstructured.Unstructured {
		r := &unstructured.Unstructured{}
		r.SetGroupVersionKind(ociRepositoryGVK)
		r.SetNamespace(testNamespace)
		r.SetName(name)
		r.SetLabels(labels)
		return r
	}
	pinned := map[string]string{ChartForLabel: "iam-service"}
	c := fake.NewClientBuilder().WithObjects(
		repo("iam-service", nil),               // unpinned, from operators before pinning
		repo("iam-service-aaaaaaaaaa", pinned), // previous chart
		repo("iam-service-bbbbbbbbbb", pinned), // current chart
		repo("account-operator-cccccccccc", map[string]string{ChartForLabel: "account-operator"}),
	).Build()

	require.NoError(t, pruneChartRepositories(t.Context(), c, testNamespace, "iam-service", "iam-service-bbbbbbbbbb", testLogger(t)))

	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(ociRepositoryGVK.GroupVersion().WithKind("OCIRepositoryList"))
	require.NoError(t, c.List(t.Context(), list))
	got := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		got = append(got, item.GetName())
	}
	assert.ElementsMatch(t, []string{"iam-service-bbbbbbbbbb", "account-operator-cccccccccc"}, got)
}
