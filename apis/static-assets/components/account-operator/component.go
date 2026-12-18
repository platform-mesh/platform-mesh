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

// Package accountoperator holds what account-operator needs inside kcp.
package accountoperator

import (
	"embed"
	"encoding/base64"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests init
var files embed.FS

// Name is the name of the component.
const Name = "account-operator"

// Component is the account-operator: the core.platform-mesh.io APIExport with
// its schemas, its bindings in :root:platform-mesh-system and :root:orgs,
// the admission webhooks of Accounts, and the APIBindingRule core, which
// makes organizations, accounts and providers bind the export. Its manifests
// are rendered with Options.Data.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	Init:      pmbootstrap.MustSub(files, "init"),
}

// Export is the name of the APIExport of the component, and of its
// APIExportEndpointSlice.
const Export = "core.platform-mesh.io"

// Options are what the manifests of the component are rendered with.
type Options struct {
	// WebhookURL is the base URL at which kcp reaches the admission
	// webhooks of the account-operator, such as https://127.0.0.1:9443.
	// Empty is its Service in a cluster.
	WebhookURL string
	// WebhookCA is the PEM CA bundle of the serving certificate of the
	// webhooks.
	WebhookCA []byte
	// WebhooksDisabled leaves the webhooks out, for an account-operator
	// that runs without them.
	WebhooksDisabled bool
}

// Data returns the options as template data. The permission claims of the
// manifests also need "apiExportRootTenancyKcpIoIdentityHash", which
// pmbootstrap.Install adds.
func (o Options) Data() map[string]any {
	ca := base64.StdEncoding.EncodeToString(o.WebhookCA)
	data := map[string]any{
		"account-operator.webhooks.core.platform-mesh.io.ca-bundle":       ca,
		"organization-validator.webhooks.core.platform-mesh.io.ca-bundle": ca,
	}
	if o.WebhooksDisabled {
		data["accountOperatorWebhooksDisabled"] = true
	}
	if o.WebhookURL != "" {
		data["accountOperatorWebhookURL"] = o.WebhookURL
	}
	return data
}
