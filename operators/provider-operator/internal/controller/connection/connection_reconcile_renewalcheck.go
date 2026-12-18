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

package connection

import (
	"context"
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/provider-operator/pkg/config"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
)

// renewalCheckReconciler sets the TokenRenewalAllowed condition. It never
// blocks delivery: the token works without renewal.
type renewalCheckReconciler struct {
	canRequestOwnToken func(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (bool, error)
}

func (r *renewalCheckReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error) {
	if !conn.DeletionTimestamp.IsZero() {
		return result{}, nil
	}

	saName := conn.Spec.ServiceAccountRef.Name
	allowed, err := r.canRequestOwnToken(ctx, cl, conn)
	switch {
	case err != nil:
		logger.LoadLoggerFromContext(ctx).Info().Err(err).Str("serviceAccount", saName).Msg("could not check whether the ServiceAccount may create tokens for itself")
		setTokenRenewalAllowed(conn, metav1.ConditionUnknown,
			pmprovidersv1alpha1.ConnectionTokenRenewalCheckFailedReason,
			"could not check whether the ServiceAccount may create tokens for itself; check that the APIBinding accepts the localsubjectaccessreviews permission claim")
	case allowed:
		setTokenRenewalAllowed(conn, metav1.ConditionTrue,
			pmprovidersv1alpha1.ConnectionTokenRequestAllowedReason,
			"the ServiceAccount may create tokens for itself")
	default:
		setTokenRenewalAllowed(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionTokenRequestForbiddenReason,
			fmt.Sprintf("the provider cannot renew its token: allow ServiceAccount %s/%s to create serviceaccounts/token for itself", conn.Namespace, saName))
	}
	return result{}, nil
}

// defaultCanRequestOwnToken asks kcp whether the Connection's ServiceAccount
// may create tokens for itself.
func defaultCanRequestOwnToken(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (bool, error) {
	clusterName, _ := mccontext.ClusterFrom(ctx)
	logicalCluster := config.LogicalClusterName(clusterName)
	saName := conn.Spec.ServiceAccountRef.Name

	review := &authorizationv1.LocalSubjectAccessReview{
		ObjectMeta: metav1.ObjectMeta{Namespace: conn.Namespace},
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User:   "system:serviceaccount:" + conn.Namespace + ":" + saName,
			Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + conn.Namespace, "system:authenticated"},
			Extra: map[string]authorizationv1.ExtraValue{
				"authentication.kcp.io/cluster-name": {logicalCluster},
				"authentication.kcp.io/scopes":       {"cluster:" + logicalCluster},
			},
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace:   conn.Namespace,
				Verb:        "create",
				Version:     "v1",
				Resource:    "serviceaccounts",
				Subresource: "token",
				Name:        saName,
			},
		},
	}
	if err := cl.Create(ctx, review); err != nil {
		return false, fmt.Errorf("create LocalSubjectAccessReview in %s: %w", conn.Namespace, err)
	}
	return review.Status.Allowed, nil
}
