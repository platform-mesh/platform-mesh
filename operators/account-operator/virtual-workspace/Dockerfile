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

# Build the access virtual workspace binaries.
#
# NOTE: the build context is the repository ROOT, not this directory, like for
# every image of this repository:
#   docker build -f operators/account-operator/virtual-workspace/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace/operators/account-operator/virtual-workspace

# cache deps before building so that source changes don't invalidate the layer
COPY operators/account-operator/virtual-workspace/go.mod operators/account-operator/virtual-workspace/go.sum ./
RUN go mod download

COPY operators/account-operator/virtual-workspace/ ./

# The server and the bootstrap run as its init container (provider rbac).
# GOARCH has no default so that the binaries match the platform the image is
# built for.
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags '-w -s' -o /workspace/bin/access-virtual-workspace ./cmd/access-virtual-workspace \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags '-w -s' -o /workspace/bin/access-virtual-workspace-init ./cmd/init

# Use distroless as minimal base image to package the marketplace binary
# Refer to https://github.com/GoogleContainerTools/distroless for more details
FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
WORKDIR /
# At the root of the image: kcp-operator starts them by path (command of the
# VirtualWorkspace, see charts/access-virtual-workspace).
COPY --from=builder /workspace/bin/access-virtual-workspace /workspace/bin/access-virtual-workspace-init /
USER 65532:65532

ENTRYPOINT ["/access-virtual-workspace"]
