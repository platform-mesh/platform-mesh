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

// Package remoteproviders exercises the Connection handshake end-to-end
// against a deployed Platform Mesh. PM's own runtime cluster plays the
// provider's cluster: the e2e Tilt group deploys
// remote-providers-agent-operator and remote-providers-agent-server into
// platform-mesh-system, and the Connection reaches the server through its
// in-cluster Service.
package remoteproviders
