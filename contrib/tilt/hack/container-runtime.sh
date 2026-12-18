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

# Runs a command (kind, Tilt) with the local container runtime. With docker
# the command runs unchanged. With podman, it is pointed at podman's
# Docker-compatible API instead.
#
#   contrib/tilt/hack/container-runtime.sh <command> [args...]
#
# With podman, the command gets:
#   DOCKER_HOST                 the podman socket, for Tilt's docker_build
#   DOCKER_BUILDKIT=0           podman's Docker API does not speak BuildKit
#   KIND_EXPERIMENTAL_PROVIDER  podman, so kind runs its nodes on podman
#   PATH                        hack/podman first, so kind runs hack/podman/docker
#
# Without CONTAINER_RUNTIME, docker is used when its daemon answers, podman
# otherwise. CONTAINER_RUNTIME=docker|podman picks one.

set -euo pipefail

hack_dir="$(cd "$(dirname "$0")" && pwd)"

die() { echo "container-runtime.sh: $*" >&2; exit 1; }
installed() { command -v "$1" > /dev/null 2>&1; }

# True when the docker CLI reaches a docker daemon. A docker command that
# runs podman (podman-docker, a symlink) does not count. It is recognized by
# the .Host.RemoteSocket field, which only podman's info output has.
docker_daemon_works() {
    installed docker && docker info > /dev/null 2>&1 \
        && ! docker info --format '{{.Host.RemoteSocket.Path}}' > /dev/null 2>&1
}

podman_works() {
    installed podman && podman info > /dev/null 2>&1
}

# Prints the runtime to use: docker or podman.
detect_runtime() {
    if [[ -n "${CONTAINER_RUNTIME:-}" ]]; then
        echo "$CONTAINER_RUNTIME"
    elif docker_daemon_works; then
        echo docker
    elif podman_works; then
        echo podman
    else
        die "neither docker nor podman works"
    fi
}

setup_docker() {
  # Nothing to set up, docker "just works"!
  true
}

# Exports the environment listed at the top for podman.
setup_podman() {
    if [[ -z "${DOCKER_HOST:-}" ]]; then
        local socket
        socket="$(podman info --format '{{.Host.RemoteSocket.Path}}')"
        # podman reports the path even when the socket unit is not running.
        [[ -S "$socket" ]] || die "podman socket $socket does not exist; start it with: systemctl --user enable --now podman.socket"
        export DOCKER_HOST="unix://$socket"
    fi
    export DOCKER_BUILDKIT=0
    export KIND_EXPERIMENTAL_PROVIDER=podman

    # Tilt loads images into kind with `kind load docker-image`, which
    # runs `docker save` internally. If the system doesn't have a symlink
    # for docker->podman, it will simply fail.
    #
    # To make it work, we insert our own "podman wrapper" script
    # into PATH, so that it can be then picked up by kind.
    export PATH="$hack_dir/podman:$PATH"
}

runtime="$(detect_runtime)"
case "$runtime" in
    docker) setup_docker ;;
    podman) setup_podman ;;
    *) die "CONTAINER_RUNTIME must be docker or podman, not $runtime" ;;
esac

exec "$@"
