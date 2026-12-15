#!/usr/bin/env sh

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

# Prints the URLs of the Tilt environment.
#
# Hostnames are <x>.pm.127-0-0-1.sslip.io, as in lib/settings.Tiltfile:
# sslip.io answers the host loopback, where kind publishes the traefik
# NodePort. The deployed PlatformMesh records what is actually running and is
# preferred once Tilt has deployed it, so this also works before `tilt up`.
#
# Also writes the kind cluster's kubeconfig to .secret/kind.kubeconfig and
# prints the Keycloak admin credentials (secret keycloak-admin), once
# Tilt has deployed Keycloak, and the Dex users when Tilt runs with --with=dex.
#
# Arguments are those given to the Tiltfile (task tilt:up -- <args>): with
# --with=dex the Dex users are printed before Tilt has deployed Dex, and the
# Keycloak admin is left out, as Dex replaces Keycloak.
#
# KIND_CLUSTER_NAME selects the cluster (default platform-mesh), PORT the
# NodePort (default 31000, PORT in lib/settings.Tiltfile), TILT_PORT the
# Tilt UI port (default 10350) and PLATFORM_NAMESPACE the namespace of
# the keycloak-admin secret (default platform-mesh-system).

die() { echo "$@" >&2; exit 1; }

ctx="kind-${KIND_CLUSTER_NAME:-platform-mesh}"

_pm_kubectl() {
    kubectl --context "$ctx" -n "${PLATFORM_NAMESPACE:-platform-mesh-system}" "$@"
}

base="$(_pm_kubectl get platformmesh platform-mesh -o jsonpath='{.spec.exposure.baseDomain}' 2> /dev/null)"
test -n "$base" || base="pm.127-0-0-1.sslip.io"

port="${PORT:-$(_pm_kubectl get platformmesh platform-mesh -o jsonpath='{.spec.exposure.port}' 2> /dev/null)}"
test -n "$port" || port=31000

base="$base:$port"
secret="$(git rev-parse --show-toplevel)/contrib/tilt/.secret"
kind_kubeconfig="$secret/kind.kubeconfig"

# The keycloak-admin secret exists only after Tilt has deployed Keycloak.
keycloak_field() {
    kubectl --context "$ctx" -n "${PLATFORM_NAMESPACE:-platform-mesh-system}" \
        get secret keycloak-admin -o jsonpath="{.data.$1}" 2> /dev/null | base64 -d 2> /dev/null
}
keycloak_user="$(keycloak_field username)"
keycloak_password="$(keycloak_field password)"
pending="(not deployed yet, rerun: task tilt:help)"

# Dex runs only with --with=dex: from the Tiltfile arguments (--with=dex,
# --with dex, comma-separated lists), else from the deployed cluster.
dex=""
with_next=""
for arg in "$@"; do
    case "$with_next$arg" in
        --with=*) list="${arg#--with=}" ;;
        --with) with_next=1; continue ;;
        1*) list="$arg" ;;
        *) list="" ;;
    esac
    with_next=""
    case ",$list," in *,dex,*) dex=1 ;; esac
done
test -n "$dex" || dex="$(_pm_kubectl get deployment dex --ignore-not-found -o name 2> /dev/null)"

keycloak="
  Keycloak admin  https://$base/keycloak/admin/
    username      ${keycloak_user:-$pending}
    password      ${keycloak_password:-$pending}"
test -z "$dex" || keycloak=""

cat <<EOF

Platform Mesh (available once Tilt has finished deploying):

  Portal          https://$base/$keycloak
  kcp API         https://kcp.api.$base
  Tilt UI         http://localhost:${TILT_PORT:-10350}/

  CA certificate  $secret/ca.crt
  kcp kubeconfig  $secret/kcp-admin.kubeconfig
  kind kubeconfig $kind_kubeconfig
  Environment     . contrib/tilt/env.sh

EOF

# Users, client id and secret are the DEX_* constants of lib/settings.Tiltfile.
if [ -n "$dex" ]; then
    cat <<EOF
  Dex             https://$base/dex
    users         admin@, dev@, viewer@portal.localhost
    password      password
    id_token      curl --cacert $secret/ca.crt \\
                    -u platform-mesh:local-dev-platform-mesh-secret \\
                    -d grant_type=password -d username=admin@portal.localhost -d password=password \\
                    -d 'scope=openid email groups' https://$base/dex/token

EOF
fi
