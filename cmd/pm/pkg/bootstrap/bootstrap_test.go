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

import "testing"

func TestRenderAccountAdmissionWebhooks(t *testing.T) {
	t.Parallel()
	for file, caKey := range accountWebhookFiles {
		t.Run(file, func(t *testing.T) {
			objects, err := renderFile(newManifestData(), file, map[string]any{caKey: "Y2E="})
			if err != nil {
				t.Fatal(err)
			}
			if len(objects) != 1 {
				t.Fatalf("got %d webhook objects, want 1", len(objects))
			}
		})
	}
}
