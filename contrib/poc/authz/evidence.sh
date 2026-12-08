#!/usr/bin/env bash

# Copyright The Platform Mesh Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -euo pipefail
context=${1:?kind context required}
root=${2:?results directory required}
k() { env -u KUBECONFIG kubectl --context "$context" -n platform-mesh-system "$@"; }

expected=$(k get secret kubeconfig-kcp-admin -o jsonpath='{.data.kubeconfig}' | base64 -d | shasum -a 256)
actual=$(shasum -a 256 < "${KUBECONFIG:?kcp administrator kubeconfig required}")
[[ $expected == "$actual" ]] || { echo 'Workspace kubeconfig does not match the kind cluster' >&2; exit 1; }

backend=$(k get platformmesh platform-mesh -o jsonpath='{.spec.authorization.backend}')
case "$backend" in
  openfga|kube) ;;
  *) echo "Unexpected PlatformMesh authorization backend: $backend" >&2; exit 1 ;;
esac
args=$(k get deploy authz-controller -o jsonpath='{.spec.template.spec.containers[0].args[*]}')
[[ "$args " == "--authorization-backend=$backend "* ]] || {
  echo "Controller disagrees with PlatformMesh authorization backend ($backend)" >&2; exit 1;
}
secrets=$(k get deploy authz-controller -o jsonpath='{.spec.template.spec.volumes[*].secret.secretName}')
[[ " $secrets " != *" kubeconfig-kcp-admin "* ]] || { echo 'Controller mounts the kcp admin kubeconfig' >&2; exit 1; }

removed=$(k get deployments -A -o json | jq -r '
  .items[] | .metadata as $meta
  | (.spec.template.spec | (.initContainers[]?, .containers[]?))
  | (.command[]?, .args[]?)
  | select(test("^--(access-backend|authorization-intent-enabled|creator-tuples-disabled|fga-creator-relation|openfga-grpc-addr)(=|$)")
      or ($meta.name == "authz-controller" and test("^--(backend|poll-interval)(=|$)")))
  | "\($meta.namespace)/\($meta.name): \(.)"
')
[[ -z $removed ]] || { printf 'Removed authorization flags found:\n%s\n' "$removed" >&2; exit 1; }

out="$root/$backend"
mkdir -p "$out"
echo "$backend" > "$out/authorization-backend.txt"
k get platformmesh platform-mesh -o jsonpath='{.spec.featureToggles[*].name}{"\n"}' > "$out/feature-toggles.txt"
echo "$args" > "$out/controller-args.txt"
echo "$secrets" > "$out/controller-secrets.txt"
k get deployments -o 'custom-columns=NAME:.metadata.name,IMAGES:.spec.template.spec.containers[*].image' > "$out/components.txt"
k get pods -o 'custom-columns=NAME:.metadata.name,IMAGE_IDS:.status.containerStatuses[*].imageID' > "$out/image-digests.txt"
for shard in rootshard/root shard/triton; do
  target="$out/${shard##*/}-authorization.txt"
  k get "$shard" -o 'jsonpath={.spec.authorization}{"\n"}{.spec.extraArgs}{"\n"}' > "$target"
  if [[ $backend == kube ]]; then
    if grep -q configSecretName "$target"; then echo "$shard registers a webhook" >&2; exit 1; fi
  else
    grep -q configSecretName "$target"
  fi
done
if [[ $backend == kube ]]; then
  if grep -Eq '^(openfga|pm-openfga-(authz-webhook|operator))([[:space:]]|-)' "$out/components.txt"; then
    echo 'OpenFGA deployments present in kube mode' >&2; exit 1
  fi
else
  k rollout status deployment/pm-openfga-authz-webhook --timeout=180s >&2
fi
git describe --always --dirty > "$out/revision.txt"
echo "$backend"
