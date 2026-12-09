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
experiment=${2:?outage, restart, recreate or eligibility required}
root="contrib/poc/authz/results/experiments/$experiment"
backend=$(bash contrib/poc/authz/evidence.sh "$context" "$root")
out="$root/$backend"
revision=$(git describe --always --dirty)
server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
base=${server%%/clusters/*}
runtime() { env -u KUBECONFIG kubectl --context "$context" -n platform-mesh-system "$@"; }
kcp() { local scope=$1; shift; kubectl --server="$base/clusters/$scope" "$@"; }
# probe <id> <assignment|revoke> <expected allowed> [user and binding name]
probe() {
  local id=$1 step=$2 allowed=$3 user=${4:-experiment-member} action=""
  local workspace=${probe_workspace:-root:orgs:org-a}
  [ "$step" = revoke ] && action=revoke
  mkdir -p "$out/$id"
  cat > "$out/$id/cases.json" <<JSON
[{"id":"$id","workspace":"$workspace","user":"$user","assignmentName":"$user","role":"member","action":"$action","expectedAllowed":$allowed}]
JSON
  go run ./contrib/poc/authz/cmd/authz-validate --backend="$backend" --revision="$revision" \
    --kcp-kubeconfig="$KUBECONFIG" --cases="$out/$id/cases.json" --output="$out/$id"
}
# Creates the named disposable account under $probe_parent as an ordinary user.
create() {
  local name=$1
  kcp "$probe_parent" --as=fixture-builder --as-group=system:authenticated create -f - <<YAML
apiVersion: core.platform-mesh.io/v1alpha1
kind: Account
metadata:
  name: $name
spec:
  type: account
  displayName: $name
YAML
  kcp "$probe_parent" wait "account/$name" --for=condition=Ready --timeout=180s
}
provider=root:providers:httpbin-provider
# grant_probe <workspace>: lets the probe user enter the workspace and create APIBindings.
grant_probe() {
  kcp "$1" apply -f - <<'YAML'
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: eligibility-probe}
rules:
  - {apiGroups: ["apis.kcp.io"], resources: ["apibindings"], verbs: ["create"]}
  - {nonResourceURLs: ["/"], verbs: ["access"]}
  - {nonResourceURLs: ["/api", "/api/*", "/apis", "/apis/*", "/openapi/*", "/version"], verbs: ["get"]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: eligibility-probe}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: eligibility-probe}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: eligibility-probe}]
YAML
}
revoke_probe() { kcp "$1" delete clusterrolebinding/eligibility-probe clusterrole/eligibility-probe --ignore-not-found >/dev/null; }
# may_bind <workspace>: prints whether an ordinary user of the workspace may bind the
# fixture export. kcp's own admission decides, with the consumer scope that
# impersonation adds; a dry run creates nothing. Any other error is not an answer.
may_bind() {
  local output
  if output=$(kcp "$1" --as=eligibility-probe --as-group=system:authenticated create --validate=false --dry-run=server -f - 2>&1 <<YAML
apiVersion: apis.kcp.io/v1alpha2
kind: APIBinding
metadata: {name: eligibility-probe}
spec:
  reference:
    export: {path: $provider, name: fixture.example.io}
YAML
  ); then
    echo true
  elif grep -q 'no permission to bind' <<<"$output"; then
    echo false
  else
    echo "$output" >&2
    return 1
  fi
}
# expect_bind <label> <workspace> <true|false>: waits for binding eligibility to converge.
expect_bind() {
  local deadline=$((SECONDS + 120)) got=""
  while [ "$SECONDS" -lt "$deadline" ]; do
    got=$(may_bind "$2" 2>/dev/null || true)
    if [ "$got" = "$3" ]; then echo "$1 bind=$3" | tee -a "$out/results.txt"; return 0; fi
    sleep 2
  done
  echo "$1: expected bind=$3, got ${got:-no answer}" >&2
  return 1
}
# Delete a generated RBAC fixture and wait for its owner to recreate it.
expect_rbac_repair() {
  local workspace=$1 resource=$2
  local original current deadline=$((SECONDS + 120))
  original=$(kcp "$workspace" get "$resource" -o jsonpath='{.metadata.uid}')
  kcp "$workspace" delete "$resource" --wait --timeout=90s >&2
  while [ "$SECONDS" -lt "$deadline" ]; do
    current=$(kcp "$workspace" get "$resource" --ignore-not-found -o jsonpath='{.metadata.uid}')
    if [ -n "$current" ] && [ "$current" != "$original" ]; then
      echo "$workspace $resource recreated"
      return 0
    fi
    sleep 2
  done
  echo "$resource was not recreated in $workspace" >&2
  return 1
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
    probe clear-restart-grant revoke false experiment-restart-grant
    unsupported=experiment-unsupported-owner
    restore() {
      runtime scale deployment/authz-controller --replicas=1 >/dev/null
      kcp root:orgs:org-a delete clusterrolebinding "$unsupported" --ignore-not-found >/dev/null
    }
    runtime scale deployment/authz-controller --replicas=0
    runtime rollout status deployment/authz-controller --timeout=180s
    if [ "$backend" = kube ]; then
      probe grant-while-stopped assignment true experiment-restart-grant
      probe revoke-while-stopped revoke false
    else
      probe grant-pending assignment false experiment-restart-grant
      probe revoke-pending revoke true
      kcp root:orgs:org-a apply -f - <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: $unsupported
  labels:
    authorization.platform-mesh.io/managed: "true"
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: "platform-mesh:owner"}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: "$(printf 'user%0512d' 0)"}]
YAML
    fi
    runtime scale deployment/authz-controller --replicas=1 >/dev/null
    runtime rollout status deployment/authz-controller --timeout=180s
    probe grant-after-restart assignment true experiment-restart-grant
    probe revoke-after-restart revoke false
    ;;
  recreate)
    probe_parent=root:orgs:org-a
    recreated=authz-recreate
    probe_workspace=$probe_parent:$recreated
    restore() { kcp "$probe_parent" delete account "$recreated" --ignore-not-found --wait --timeout=180s >/dev/null; }
    create "$recreated"
    kcp "$probe_parent" get account "$recreated" -o jsonpath='{.metadata.uid}' > "$out/original-uid.txt"
    probe original-account assignment true
    kcp "$probe_parent" delete account "$recreated" --wait=true --timeout=180s
    create "$recreated"
    kcp "$probe_parent" get account "$recreated" -o jsonpath='{.metadata.uid}' > "$out/recreated-uid.txt"
    if cmp -s "$out/original-uid.txt" "$out/recreated-uid.txt"; then echo 'account UID did not change' >&2; exit 1; fi
    # The recreated account has a new workspace without the old assignment, so the
    # previous user's permission must not return.
    mkdir -p "$out/recreated"
    echo "[{\"id\":\"recreated-account-isolation\",\"workspace\":\"$probe_workspace\",\"user\":\"experiment-member\",\"expectedAllowed\":false}]" > "$out/recreated/cases.json"
    go run ./contrib/poc/authz/cmd/authz-validate --backend="$backend" --revision="$revision" --kcp-kubeconfig="$KUBECONFIG" --cases="$out/recreated/cases.json" --output="$out/recreated"
    ;;
  eligibility)
    # Wildcard binding eligibility: an APIExportPolicy with a trailing :* reaches
    # every account under the prefix, also accounts created later.
    [ "$backend" = kube ] || { echo 'eligibility requires the kube backend' >&2; exit 2; }
    probe_parent=root:orgs:org-a
    org_a=root:orgs:org-a
    org_b=root:orgs:org-b
    disposable=$probe_parent:disposable
    policy=authz-poc-eligibility
    policy_resource=apiexportpolicies.core.platform-mesh.io
    mkdir -p "$out"
    : > "$out/results.txt"
    restore() {
      kcp root:orgs delete "$policy_resource" "$policy" --ignore-not-found --wait --timeout=180s >/dev/null || true
      kcp "$probe_parent" delete account disposable --ignore-not-found --wait --timeout=180s >/dev/null || true
      revoke_probe "$org_a" || true
      revoke_probe "$org_b" || true
    }
    grant_probe "$org_a"
    grant_probe "$org_b"
    kcp "$provider" apply -f contrib/poc/authz/fixture-export.yaml
    # Not eligible before any policy exists.
    expect_bind org-a-before-policy "$org_a" false
    kcp root:orgs apply -f - <<YAML
apiVersion: core.platform-mesh.io/v1alpha1
kind: APIExportPolicy
metadata:
  name: $policy
spec:
  apiExportRef:
    name: fixture.example.io
    clusterPath: $provider
  allowPathExpressions:
    - ":root:orgs:org-a:*"
YAML
    # Allowed first: wait for eligibility before checking isolation or revocation.
    expect_bind org-a-eligible "$org_a" true
    expect_bind org-b-not-eligible "$org_b" false
    create disposable
    grant_probe "$disposable"
    expect_bind new-descendant-eligible "$disposable" true
    uid=$(kcp root:orgs get "$policy_resource" "$policy" -o jsonpath='{.metadata.uid}')
    role="platform-mesh:apiexportpolicy:$uid"
    kcp "$provider" get clusterrole "$role" -o name > "$out/provider-rbac.txt"
    kcp "$provider" get clusterrolebindings -l "authorization.platform-mesh.io/policy=$uid" -o json |
      jq -er --arg role "$role" '
        .items | select(length > 0 and all(.[];
          (.metadata.name | startswith($role + ":")) and .roleRef.name == $role
        )) | .[].metadata.name
      ' >> "$out/provider-rbac.txt"
    binding=$(sed -n '2p' "$out/provider-rbac.txt")
    expect_rbac_repair "$provider" "clusterrolebinding/$binding" | tee "$out/drift-repair.txt"
    expect_rbac_repair "$probe_parent" clusterrolebinding/platform-mesh:account:disposable:owner |
      tee -a "$out/drift-repair.txt"
    kcp root:orgs delete "$policy_resource" "$policy" --wait --timeout=180s
    expect_bind org-a-revoked "$org_a" false
    expect_bind descendant-revoked "$disposable" false
    ;;
  *) echo 'unknown experiment' >&2; exit 2;;
esac
