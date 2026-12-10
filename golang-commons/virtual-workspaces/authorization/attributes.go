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

package authorization

import (
	"context"

	"k8s.io/apiserver/pkg/authorization/authorizer"
)

// attributeHolder is a cheat to be able to replace information in an existing
// context (instead of returning a new context with the given data). This cheat
// is used to setup an empty holder in the virtual workspace's path resolver and
// then filled in by the authorizer. Later the information is then used by the
// storage wrapper for filtering.
type attributeHolder struct {
	Attributes authorizer.Attributes
}

type attributeHolderCtxKeyType int

const attributeHolderCtxKey attributeHolderCtxKeyType = iota

func WithAttributeHolder(parent context.Context) context.Context {
	return context.WithValue(parent, attributeHolderCtxKey, &attributeHolder{})
}

func UpdateAttributes(ctx context.Context, attributes authorizer.Attributes) {
	holder, ok := ctx.Value(attributeHolderCtxKey).(*attributeHolder)
	if !ok {
		return
	}
	holder.Attributes = attributes
}

// contextualAuthorizationWrapper wraps an actual authorizer and takes care of
// injecting the auth attributes into the context. It's its own wrapper to
// ensure no caching shenanigans could interfere with the correctness of the
// attributes in the current context.
type contextualAuthorizationWrapper struct {
	delegate authorizer.Authorizer
}

func NewAttributesKeeper(delegate authorizer.Authorizer) authorizer.Authorizer {
	return &contextualAuthorizationWrapper{
		delegate: delegate,
	}
}

func (w *contextualAuthorizationWrapper) Authorize(ctx context.Context, attr authorizer.Attributes) (authorized authorizer.Decision, reason string, err error) {
	UpdateAttributes(ctx, attr)

	return w.delegate.Authorize(ctx, attr)
}

// ConditionsAwareAuthorize mirrors Authorize; this wrapper is not conditions-aware.
func (w *contextualAuthorizationWrapper) ConditionsAwareAuthorize(ctx context.Context, attr authorizer.Attributes) authorizer.ConditionsAwareDecision {
	return authorizer.ConditionsAwareDecisionFromParts(w.Authorize(ctx, attr))
}

// EvaluateConditions fails closed because this wrapper is not conditions-aware.
func (w *contextualAuthorizationWrapper) EvaluateConditions(_ context.Context, _ authorizer.ConditionsAwareDecision, _ authorizer.ConditionsData) (authorizer.Decision, string, error) {
	return authorizer.DecisionDeny, "", authorizer.ErrorConditionEvaluationNotSupported
}
