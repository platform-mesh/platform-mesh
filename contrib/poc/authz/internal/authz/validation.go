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

package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ValidationCase makes expected results explicit; the runner never substitutes
// backend checks for actual API access or silently treats transport errors as deny.
type ValidationCase struct {
	Group     string `json:"group,omitempty"`
	Version   string `json:"version,omitempty"`
	Resource  string `json:"resource,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	Verb      string `json:"verb,omitempty"`
	ID        string `json:"id"`
	// Workspace is the account workspace path; assignments are created there.
	Workspace      string         `json:"workspace"`
	User           string         `json:"user"`
	AssignmentName string         `json:"assignmentName,omitempty"`
	Role           string         `json:"role,omitempty"`
	Before         string         `json:"before,omitempty"`
	Spec           map[string]any `json:"spec,omitempty"`
	// Action "revoke" deletes the named assignment; otherwise it is created if missing.
	Action          string `json:"action,omitempty"`
	ExpectedAllowed bool   `json:"expectedAllowed"`
	// ExpectedReason "Pending" expects a revoked assignment whose projection has not
	// yet released its finalizer.
	ExpectedReason string `json:"expectedReason,omitempty"`
}

// ParseCases decodes a case file strictly, so a stale or misspelled field is
// reported instead of silently changing what a scenario tests.
func ParseCases(data []byte) ([]ValidationCase, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var cases []ValidationCase
	if err := decoder.Decode(&cases); err != nil {
		return nil, fmt.Errorf("parsing cases: %w", err)
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no scenarios")
	}
	for _, c := range cases {
		if c.ID == "" || c.Workspace == "" || c.User == "" {
			return nil, fmt.Errorf("case %q: id, workspace and user are required", c.ID)
		}
		if !slices.Contains([]string{"", "observe", "revoke", "absent"}, c.Action) {
			return nil, fmt.Errorf("case %q: unsupported action %q", c.ID, c.Action)
		}
		if !slices.Contains([]string{"", "bind-provider", "override-provider", "iam-assign", "iam-remove", "reconcile-creator"}, c.Before) {
			return nil, fmt.Errorf("case %q: unknown fixture operation %q", c.ID, c.Before)
		}
		if c.Action != "" && c.AssignmentName == "" {
			return nil, fmt.Errorf("case %q needs an assignment name", c.ID)
		}
		if c.Action == "" && c.AssignmentName != "" && c.Role == "" {
			return nil, fmt.Errorf("case %q: a new assignment needs a role", c.ID)
		}
	}
	return cases, nil
}

// ValidationResult records observed API and access-review behavior.
type ValidationResult struct {
	ReviewMode     string             `json:"reviewMode,omitempty"`
	ID             string             `json:"id"`
	Classification string             `json:"classification"`
	APIAllowed     bool               `json:"apiAllowed"`
	ReviewAllowed  bool               `json:"reviewAllowed"`
	Reason         string             `json:"reason,omitempty"`
	Seconds        float64            `json:"seconds"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

// ValidationReport is the reproducible evidence bundle index.
type ValidationReport struct {
	Profile      string             `json:"profile"`
	Revision     string             `json:"revision"`
	Started      time.Time          `json:"started"`
	IdentityMode string             `json:"identityMode"`
	Results      []ValidationResult `json:"results"`
}

// ValidateCases mutates assignments as administrator and probes each resource as the case user.
func ValidateCases(ctx context.Context, base *rest.Config, schemeClient ClientFor, cases []ValidationCase, before func(context.Context, ValidationCase) error) ([]ValidationResult, error) {
	results := make([]ValidationResult, 0, len(cases))
	for _, test := range cases {
		if test.Resource == "" {
			test.Group = "core.platform-mesh.io"
			test.Resource = "accountinfos"
			test.Name = "account"
		}
		if test.Version == "" {
			test.Version = "v1alpha1"
		}
		if test.Verb == "" {
			test.Verb = "get"
		}
		start := time.Now()
		result := ValidationResult{ID: test.ID, Classification: "defect"}
		err := func() error {
			if test.ID == "" || test.Workspace == "" || test.User == "" {
				return fmt.Errorf("id, workspace and user are required")
			}
			if test.Before != "" {
				if before == nil {
					return fmt.Errorf("fixture operation %q is unavailable", test.Before)
				}
				if err := before(ctx, test); err != nil {
					return err
				}
			}
			source, err := schemeClient(test.Workspace)
			if err != nil {
				return err
			}
			target := test.Workspace
			var assignment pmauthorizationv1alpha1.RoleAssignment
			if test.AssignmentName != "" {
				err := source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: test.AssignmentName}, &assignment)
				switch {
				case test.Action == "observe" || test.Action == "absent":
					// The account operator or IAM owns this mutation.
				case test.Action == "revoke":
					if err == nil && assignment.DeletionTimestamp.IsZero() {
						if err := source.Delete(ctx, &assignment, ctrlruntimeclient.Preconditions{UID: &assignment.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
							return err
						}
					} else if ctrlruntimeclient.IgnoreNotFound(err) != nil {
						return err
					}
				case apierrors.IsNotFound(err):
					assignment = pmauthorizationv1alpha1.RoleAssignment{ObjectMeta: metav1.ObjectMeta{Name: test.AssignmentName, Labels: map[string]string{"authz.platform-mesh.io/validation": "true"}}, Spec: pmauthorizationv1alpha1.RoleAssignmentSpec{Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: test.User}, RoleRef: test.Role}}
					if err := source.Create(ctx, &assignment); err != nil {
						return err
					}
				case err != nil:
					return err
				}
			}
			cfg := WorkspaceConfig(base, target)
			cfg.Impersonate = rest.ImpersonationConfig{UserName: test.User, Groups: []string{"system:authenticated"}}
			// Resolve resource types with the administrator mapper even after workspace access is revoked.
			measured, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: source.Scheme(), Mapper: source.RESTMapper()})
			if err != nil {
				return err
			}
			kube, err := kubernetes.NewForConfig(cfg)
			if err != nil {
				return err
			}
			attemptCtx, cancel := context.WithTimeout(ctx, 6*time.Minute)
			defer cancel()
			for {
				ready := true
				if test.AssignmentName != "" {
					err := source.Get(attemptCtx, ctrlruntimeclient.ObjectKey{Name: test.AssignmentName}, &assignment)
					switch {
					case (test.Action == "revoke" || test.Action == "absent") && apierrors.IsNotFound(err):
						// The projection released the assignment after revoking it.
						result.Conditions = nil
						ready = test.ExpectedReason == ""
					case test.Action == "observe" && apierrors.IsNotFound(err):
						ready = false
					case err != nil:
						return err
					case test.Action == "absent":
						ready = false
					case test.Action == "revoke":
						// The assignment is terminating; its projection finalizer is still held.
						result.Conditions = assignment.Status.Conditions
						ready = test.ExpectedReason == "Pending" && !assignment.DeletionTimestamp.IsZero()
					default:
						if assignment.Spec.Subject.Name != test.User || assignment.Spec.RoleRef != test.Role {
							return fmt.Errorf("assignment %s has unexpected subject or role", assignment.Name)
						}
						result.Conditions = assignment.Status.Conditions
						ready = assignment.Status.ObservedGeneration == assignment.Generation && meta.IsStatusConditionTrue(assignment.Status.Conditions, "Reconciled")
						if test.ExpectedReason != "" {
							condition := meta.FindStatusCondition(assignment.Status.Conditions, "Reconciled")
							ready = condition != nil && condition.ObservedGeneration == assignment.Generation && condition.Reason == test.ExpectedReason
						}
					}
				}
				var getErr error
				object := &unstructured.Unstructured{}
				gvk, err := source.RESTMapper().KindFor(schema.GroupVersionResource{Group: test.Group, Version: test.Version, Resource: test.Resource})
				if err != nil {
					return fmt.Errorf("discovering %s: %w", test.Resource, err)
				}
				object.SetGroupVersionKind(gvk)
				object.SetName(test.Name)
				object.SetNamespace(test.Namespace)
				key := ctrlruntimeclient.ObjectKeyFromObject(object)
				switch test.Verb {
				case "get":
					getErr = measured.Get(attemptCtx, key, object)
				case "create":
					if test.Spec != nil {
						object.Object["spec"] = test.Spec
					}
					getErr = measured.Create(attemptCtx, object, ctrlruntimeclient.DryRunAll)
				case "update":
					if err := source.Get(attemptCtx, key, object); err != nil {
						return err
					}
					getErr = measured.Update(attemptCtx, object, ctrlruntimeclient.DryRunAll)
				case "patch":
					getErr = measured.Patch(attemptCtx, object, ctrlruntimeclient.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"authz.platform-mesh.io/probe":"true"}}}`)), ctrlruntimeclient.DryRunAll)
				case "delete":
					getErr = measured.Delete(attemptCtx, object, ctrlruntimeclient.DryRunAll)
				default:
					return fmt.Errorf("unsupported probe verb %q", test.Verb)
				}
				if getErr != nil && !apierrors.IsForbidden(getErr) {
					return fmt.Errorf("API probe failed before an authorization decision: %w", getErr)
				}
				result.APIAllowed = getErr == nil
				review, err := kube.AuthorizationV1().SelfSubjectAccessReviews().Create(attemptCtx, &authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{Group: test.Group, Version: test.Version, Resource: test.Resource, Namespace: test.Namespace, Name: test.Name, Verb: test.Verb}}}, metav1.CreateOptions{})
				result.ReviewMode = "SelfSubjectAccessReview"
				if apierrors.IsForbidden(err) {
					// A revoked identity may lack permission even to create an
					// SSAR. Submit an exact-subject SAR through the same target
					// kcp chain, retaining this distinction in the evidence.
					admin, adminErr := kubernetes.NewForConfig(WorkspaceConfig(base, target))
					if adminErr != nil {
						return adminErr
					}
					sar, sarErr := admin.AuthorizationV1().SubjectAccessReviews().Create(attemptCtx, &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{User: test.User, Groups: []string{"system:authenticated"}, ResourceAttributes: &authorizationv1.ResourceAttributes{Group: test.Group, Version: test.Version, Resource: test.Resource, Namespace: test.Namespace, Name: test.Name, Verb: test.Verb}}}, metav1.CreateOptions{})
					if sarErr != nil {
						return fmt.Errorf("subject access review: %w", sarErr)
					}
					review = &authorizationv1.SelfSubjectAccessReview{Status: sar.Status}
					err = nil
					result.ReviewMode = "SubjectAccessReview (administrator submitted)"
				}
				if err != nil {
					return fmt.Errorf("self access review: %w", err)
				}
				if review.Status.EvaluationError != "" {
					return fmt.Errorf("self access review evaluation failed: %s", review.Status.EvaluationError)
				}
				result.ReviewAllowed = review.Status.Allowed
				if ready && result.APIAllowed == test.ExpectedAllowed && result.ReviewAllowed == test.ExpectedAllowed {
					result.Classification = "preserved"
					return nil
				}
				select {
				case <-attemptCtx.Done():
					return fmt.Errorf("did not converge within 6m")
				case <-time.After(time.Second):
				}
			}
		}()
		result.Seconds = time.Since(start).Seconds()
		if err != nil {
			result.Reason = err.Error()
		}
		results = append(results, result)
	}
	return results, nil
}

// WorkspaceConfig copies credentials and selects a target kcp workspace.
func WorkspaceConfig(base *rest.Config, workspace string) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.Host = strings.Split(cfg.Host, "/clusters/")[0] + "/clusters/" + workspace
	return cfg
}

// WriteReport writes JSON, Markdown and JUnit without hiding scenario failures.
func WriteReport(directory string, report ValidationReport) error {
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "results.json"), append(data, '\n'), 0644); err != nil {
		return err
	}
	var markdown strings.Builder
	fmt.Fprintf(&markdown, "# Authorization PoC results: %s\n\nRevision: %s\n\nIdentity: %s\n\n| Scenario | Result | API allow | Review allow | Seconds | Detail |\n|---|---|---|---|---|---|\n", report.Profile, report.Revision, report.IdentityMode)
	type junitCase struct {
		Name    string  `xml:"name,attr"`
		Time    string  `xml:"time,attr"`
		Failure *string `xml:"failure,omitempty"`
	}
	suite := struct {
		XMLName xml.Name    `xml:"testsuite"`
		Name    string      `xml:"name,attr"`
		Cases   []junitCase `xml:"testcase"`
	}{Name: report.Profile}
	for _, r := range report.Results {
		detail := strings.ReplaceAll(strings.ReplaceAll(r.Reason, "|", "/"), "\n", " ")
		fmt.Fprintf(&markdown, "| %s | %s | %t | %t | %.3f | %s |\n", r.ID, r.Classification, r.APIAllowed, r.ReviewAllowed, r.Seconds, detail)
		item := junitCase{Name: r.ID, Time: fmt.Sprintf("%.3f", r.Seconds)}
		if r.Classification == "defect" {
			reason := r.Reason
			item.Failure = &reason
		}
		suite.Cases = append(suite.Cases, item)
	}
	if err := os.WriteFile(filepath.Join(directory, "results.md"), []byte(markdown.String()), 0644); err != nil {
		return err
	}
	data, err = xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "junit.xml"), data, 0644)
}
