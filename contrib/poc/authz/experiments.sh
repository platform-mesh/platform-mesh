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
experiment=${2:?outage, restart or recreate required}
root="contrib/poc/authz/results/experiments/$experiment"
backend=$(bash contrib/poc/authz/evidence.sh "$context" "$root")
out="$root/$backend"
revision=$(git describe --always --dirty)
server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
base=${server%%/clusters/*}
runtime() { env -u KUBECONFIG kubectl --context "$context" -n platform-mesh-system "$@"; }
kcp() { local scope=$1; shift; kubectl --server="$base/clusters/$scope" "$@"; }
# probe <id> <assignment|revoke> <expected allowed> [expected reason]
probe() {
  local id=$1 step=$2 allowed=$3 reason=${4:-} action=""
  local workspace=${probe_workspace:-root:orgs:org-a}
  [ "$step" = revoke ] && action=revoke
  mkdir -p "$out/$id"
  cat > "$out/$id/cases.json" <<JSON
[{"id":"$id","workspace":"$workspace","user":"experiment-member","assignmentName":"experiment-member","role":"member","action":"$action","expectedAllowed":$allowed,"expectedReason":"$reason"}]
JSON
  go run ./contrib/poc/authz/cmd authz-validate --backend="$backend" --revision="$revision" \
    --kcp-kubeconfig="$KUBECONFIG" --cases="$out/$id/cases.json" --output="$out/$id"
}
restore() { :; }
trap restore EXIT
case "$experiment" in
  outage)
    [ "$backend" = openfga ] || { echo 'outage requires OpenFGA' >&2; exit 2; }
    probe healthy assignment true
    restore() { runtime scale deployment/openfga --replicas=1 >/dev/null; }
    runtime scale deployment/openfga --replicas=0
    runtime rollout status deployment/openfga --timeout=180s
    probe backend-offline assignment false
    # Administrator/system access is recorded separately from ordinary access.
    kcp root:orgs get account org-a -o name > "$out/system-access.txt"
    restore
    runtime rollout status deployment/openfga --timeout=180s
    probe recovered assignment true
    ;;
  restart)
    probe healthy assignment true
    restore() { runtime scale deployment/authz-controller --replicas=1 >/dev/null; }
    runtime scale deployment/authz-controller --replicas=0
    runtime rollout status deployment/authz-controller --timeout=180s
    probe projection-pending revoke true Pending
    restore
    runtime rollout status deployment/authz-controller --timeout=180s
    probe projection-recovered revoke false
    ;;
  recreate)
    probe_parent=root:orgs:org-a
    probe_workspace=$probe_parent:disposable
    create() {
      kcp "$probe_parent" --as=fixture-builder --as-group=system:authenticated create -f - <<'YAML'
apiVersion: core.platform-mesh.io/v1alpha1
kind: Account
metadata:
  name: disposable
spec:
  type: account
  displayName: disposable
YAML
      kcp "$probe_parent" wait account/disposable --for=condition=Ready --timeout=180s
    }
    create
    kcp "$probe_parent" get account disposable -o jsonpath='{.metadata.uid}' > "$out/original-uid.txt"
    probe original-account assignment true
    kcp "$probe_parent" delete account disposable --wait=true --timeout=180s
    create
    kcp "$probe_parent" get account disposable -o jsonpath='{.metadata.uid}' > "$out/recreated-uid.txt"
    if cmp -s "$out/original-uid.txt" "$out/recreated-uid.txt"; then echo 'account UID did not change' >&2; exit 1; fi
    # The recreated account has a new workspace without the old assignment, so the
    # previous user's permission must not return.
    mkdir -p "$out/recreated"
    echo "[{\"id\":\"recreated-account-isolation\",\"workspace\":\"$probe_workspace\",\"user\":\"experiment-member\",\"expectedAllowed\":false}]" > "$out/recreated/cases.json"
    go run ./contrib/poc/authz/cmd authz-validate --backend="$backend" --revision="$revision" --kcp-kubeconfig="$KUBECONFIG" --cases="$out/recreated/cases.json" --output="$out/recreated"
    ;;
  *) echo 'unknown experiment' >&2; exit 2;;
esac
