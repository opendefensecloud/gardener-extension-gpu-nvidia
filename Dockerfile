# a change on the base
# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0

# The builder runs on the native platform and cross-compiles, so that no emulation is needed.
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS builder

# Fail instead of downloading another toolchain if go.mod needs a newer one than this image has.
ENV GOTOOLCHAIN=local
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
ARG EFFECTIVE_VERSION
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH make build

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.source="https://github.com/opendefensecloud/gardener-extension-gpu-nvidia"

COPY --from=builder /src/bin/gardener-extension-gpu-nvidia /gardener-extension-gpu-nvidia
# The binary contains NVIDIA's chart, and its licence asks to pass on a copy.
COPY LICENSE NOTICE.md /

ENTRYPOINT ["/gardener-extension-gpu-nvidia"]
