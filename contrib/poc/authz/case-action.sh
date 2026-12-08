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
action=$1 workspace=$2 user=$3 role=$4
server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
base=${server%%/clusters/*}
provider=root:providers:httpbin-provider
k() { local ws=$1; shift; kubectl --server="$base/clusters/$ws" "$@"; }
case "$action" in
  bind-provider)
    k "$provider" apply -f "$(dirname "$0")/fixture-export.yaml"
    k "$workspace" apply -f - <<YAML
apiVersion: apis.kcp.io/v1alpha2
kind: APIBinding
metadata:
  name: authz-poc-widgets
spec:
  reference:
    export:
      path: $provider
      name: fixture.example.io
YAML
    k "$workspace" wait apibinding/authz-poc-widgets '--for=jsonpath={.status.boundResources[?(@.resource=="widgets")].resource}=widgets' --timeout=180s
    ;;
  override-provider)
    k "$provider" apply -f - <<'YAML'
apiVersion: providers.platform-mesh.io/v1alpha1
kind: ProviderPermissions
metadata:
  name: authz-poc-widgets
spec:
  apiExport:
    ref:
      name: fixture.example.io
  permissions:
    widget.fixture.example.io:
      defaultPermissions:
        create: member
YAML
    ;;
  iam-assign|iam-remove)
    python3 "$(dirname "$0")/iam_probe.py" "$action" "$workspace" "$user" "$role"
    ;;
  reconcile-creator)
    # Trigger another Account reconciliation after deleting its creator binding.
    parent=${workspace%:*}
    account=${workspace##*:}
    generation=$(k "$parent" patch account "$account" --type=merge \
      -p "{\"spec\":{\"description\":\"revocation probe $(date +%s)\"}}" -o jsonpath='{.metadata.generation}')
    k "$parent" wait account/"$account" "--for=jsonpath={.status.conditions[?(@.type=='AuthorizationIntent')].observedGeneration}=$generation" --timeout=180s
    ;;
  *) exit 2 ;;
esac
