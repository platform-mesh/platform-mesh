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

// Package pins holds the drift test for third-party version pins.
//
// third_party/<dir>/component-constructor.yaml is the inventory of the
// third-party charts and images a release ships through OCM. A few of those
// versions are written down a second time elsewhere: as an image tag in chart
// values, in the shipped profile, or as a dependency version of the
// prerequisites chart. The test in this package fails when any such copy
// disagrees with the constructor, so that a bump in one place cannot be
// forgotten in the other.
package pins
