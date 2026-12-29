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

package util

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEncodeDecodeUserID(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "plain email is unchanged",
			raw:  "alice@example.com",
			want: "alice@example.com",
		},
		{
			name: "oidc colon prefix",
			raw:  "oidc:alice@example.com",
			want: "oidc%3Aalice@example.com",
		},
		{
			name: "kcp default issuer#sub format",
			raw:  "https://issuer.example/dex#sub-123",
			want: "https%3A//issuer.example/dex%23sub-123",
		},
		{
			name: "kubernetes service account",
			raw:  "system:serviceaccount:ns:name",
			want: "system%3Aserviceaccount%3Ans%3Aname",
		},
		{
			name: "literal percent stays injective",
			raw:  "oidc%3Aalice",
			want: "oidc%253Aalice",
		},
		{
			name: "empty string",
			raw:  "",
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EncodeUserID(tc.raw)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, ":")
			assert.NotContains(t, got, "#")
			assert.Equal(t, tc.raw, DecodeUserID(got))
			assert.Equal(t, "user:"+tc.want, FormatUser(tc.raw))
		})
	}

	t.Run("distinct inputs do not collide", func(t *testing.T) {
		assert.NotEqual(t, EncodeUserID("oidc:alice"), EncodeUserID("oidc.alice"))
		assert.NotEqual(t, EncodeUserID("oidc:alice"), EncodeUserID("oidc%3Aalice"))
		assert.NotEqual(t, EncodeUserID("issuer#sub"), EncodeUserID("issuer:sub"))
	})

	t.Run("invalid percent escape falls back to raw", func(t *testing.T) {
		assert.Equal(t, "bad%ZZescape", DecodeUserID("bad%ZZescape"))
	})
}
