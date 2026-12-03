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

set -Eeuo pipefail
context=$1 root=$2 revision=$3
here=$(dirname "$0")
backend=$(bash "$here/evidence.sh" "$context" "$root" "${4:-}")
out="$root/$backend"
echo "in progress ($revision)" > "$out/run-status.txt"
trap 'echo "failed ($revision)" > "$out/run-status.txt"' ERR
cases="$here/cases.json"
if [[ $backend == baseline ]]; then
  cases="$here/cases-baseline.json"
else
  bash "$here/reset.sh"
fi
start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
go run ./contrib/poc/authz/cmd authz-validate --backend="$backend" --revision="$revision" \
  --kcp-kubeconfig="$KUBECONFIG" --cases="$cases" --fixture-script="$here/case-action.sh" --output="$out"

if [[ $backend == openfga ]]; then
  k() { env -u KUBECONFIG kubectl --context "$context" -n platform-mesh-system "$@"; }
  k logs deployment/pm-openfga-authz-webhook --since-time="$start" |
    grep 'calling fga' | grep 'fixture_example_io_widgets' > "$out/webhook-checks.txt"
  server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
  info=$(kubectl --server="${server%%/clusters/*}/clusters/root:orgs:org-a" get accountinfo account -o json)
  store=$(jq -er '.spec.fga.store.id | select(length>0)' <<< "$info")
  origin=$(jq -er '.spec.account.originClusterId | select(length>0)' <<< "$info")
  object="role:core_platform-mesh_io_account/$origin/org-a/owner"
  svcport=$(k get svc openfga -o json | jq -er '.spec.ports[] | select(.port==8080) | .name')
  proxy="/api/v1/namespaces/platform-mesh-system/services/http:openfga:$svcport/proxy"
  read_tuple() {
    local key
    key=$(jq -nc --arg user "$1" --arg relation "$2" --arg object "$3" '{user:$user,relation:$relation,object:$object}')
    jq -nc --argjson key "$key" '{tuple_key:$key,consistency:"HIGHER_CONSISTENCY"}' |
      k create --raw "$proxy/stores/$store/read" -f - |
      jq -ec --argjson key "$key" --arg store "$store" '.tuples[] | select(.key.condition == null and (.key | del(.condition)) == $key) | {store:$store,key:.key}'
  }
  {
    read_tuple user:dev@portal.localhost assignee "$object"
    read_tuple "$object#assignee" owner "core_platform-mesh_io_account:$origin/org-a"
  } > "$out/org-store-tuples.jsonl"
fi
echo "passed ($revision)" > "$out/run-status.txt"
