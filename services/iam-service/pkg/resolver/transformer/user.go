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

package transformer

import (
	"strings"

	pmjwt "go.platform-mesh.io/golang-commons/jwt"
	"go.platform-mesh.io/iam-service/pkg/config"
	"go.platform-mesh.io/iam-service/pkg/graph"
)

type UserTransformer struct {
	serviceCfg *config.JWTConfig
}

func NewUserTransformer(serviceCfg *config.JWTConfig) *UserTransformer {
	return &UserTransformer{
		serviceCfg: serviceCfg,
	}
}

func (t *UserTransformer) prefix() string {
	if t == nil || t.serviceCfg == nil || t.serviceCfg.UsernamePrefix == "-" {
		return ""
	}
	return t.serviceCfg.UsernamePrefix
}

func (t *UserTransformer) Transform(user *graph.User) *graph.User {
	if user == nil || t == nil || t.serviceCfg == nil {
		return user
	}

	user.Email = t.StripPrefix(user.Email)

	switch t.serviceCfg.UserIDClaim {
	case "email", "mail":
		if user.Email != "" {
			user.UserID = user.Email
		}
	default:
		// no-op
	}

	if user.UserID != "" {
		user.UserID = t.FormatUserID(user.UserID)
	}

	return user
}

// TokenUserID extracts the user ID from webToken according to UserIDClaim
// and prepends UsernamePrefix when configured.
func (t *UserTransformer) TokenUserID(webToken pmjwt.WebToken) string {
	var claim string
	if t == nil || t.serviceCfg == nil {
		return strings.TrimSpace(webToken.Subject)
	}

	switch t.serviceCfg.UserIDClaim {
	case "email", "mail":
		claim = webToken.Mail
	case "sub", "":
		claim = webToken.Subject
	default:
		if v, ok := webToken.Claims.String(t.serviceCfg.UserIDClaim); ok {
			claim = v
		}
	}

	return t.FormatUserID(claim)
}

// FormatUserID prepends UsernamePrefix to id when id is non-empty and not
// already prefixed.
func (t *UserTransformer) FormatUserID(id string) string {
	id = strings.TrimSpace(id)
	prefix := t.prefix()
	if id == "" || prefix == "" {
		return id
	}
	if strings.HasPrefix(id, prefix) {
		return id
	}
	return prefix + id
}

// StripPrefix removes UsernamePrefix from id if configured.
func (t *UserTransformer) StripPrefix(id string) string {
	id = strings.TrimSpace(id)
	prefix := t.prefix()
	if prefix == "" {
		return id
	}
	return strings.TrimPrefix(id, prefix)
}
