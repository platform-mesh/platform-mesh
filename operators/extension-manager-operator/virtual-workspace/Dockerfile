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

# Build the extension-manager-virtual-workspace binary.
#
# NOTE: the build context is the repository ROOT, not this directory.
# The module is linked to the shared in-repo modules through the
# go.mod replace directives, so those module sources must be present in the build:
#   docker build -f operators/extension-manager-operator/virtual-workspace/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace

# Local modules used by go.mod replace directives.
COPY apis/ apis/
COPY golang-commons/ golang-commons/
COPY subroutines/ subroutines/
COPY operators/extension-manager-operator/virtual-workspace/ operators/extension-manager-operator/virtual-workspace/

WORKDIR /workspace/operators/extension-manager-operator/virtual-workspace

# cache deps before building so that source changes don't invalidate the layer
RUN go mod download

# Build
# the GOARCH has not a default value to allow the binary be built according to the host where the command
# was called. For example, if we call make docker-build in a local env which has the Apple Silicon M1 SO
# the docker BUILDPLATFORM arg will be linux/arm64 when for Apple x86 it will be linux/amd64. Therefore,
# by leaving it empty we can ensure that the container and binary shipped on it will have the same platform.
RUN CGO_ENABLED=0 GOFIPS140=certified GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags '-w -s' -o /workspace/extension-manager-virtual-workspace main.go

# Use distroless as minimal base image to package the extension-manager-virtual-workspace binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
WORKDIR /
COPY --from=builder /workspace/extension-manager-virtual-workspace /app/extension-manager-virtual-workspace
USER 65532:65532

ENTRYPOINT ["/app/extension-manager-virtual-workspace"]
