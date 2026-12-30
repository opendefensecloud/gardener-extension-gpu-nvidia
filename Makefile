# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0

NAME  := gardener-extension-gpu-nvidia
IMAGE := ghcr.io/opendefensecloud/$(NAME)

GOLANGCI_LINT_VERSION := v2.16.0
GOVULNCHECK_VERSION   := v1.11.0

# The version that the binary reports. The Dockerfile passes it on.
EFFECTIVE_VERSION ?= $(shell cat VERSION)

LD_FLAGS := -w \
	-X k8s.io/component-base/version.gitVersion=$(EFFECTIVE_VERSION) \
	-X k8s.io/component-base/version/verflag.programName=$(NAME)

.PHONY: build
build: ## Build the binary for GOOS and GOARCH into bin/.
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LD_FLAGS)" -o bin/$(NAME) ./cmd/$(NAME)

.PHONY: test
test: ## Run the unit tests.
	go test -race ./...

.PHONY: lint
lint: ## Check style and formatting.
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...

.PHONY: vuln
vuln: ## Look for known vulnerabilities in the code that we call.
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

.PHONY: chart
chart: ## Check the chart and render it with one and two replicas. This needs Helm, but no cluster.
	helm lint --strict charts/$(NAME)
	helm template charts/$(NAME) --set replicaCount=1 > /dev/null
	helm template charts/$(NAME) --set replicaCount=2 > /dev/null

.PHONY: image
image: ## Build the image for the local platform and load it into Docker.
	docker buildx build --load --build-arg EFFECTIVE_VERSION=$(EFFECTIVE_VERSION) -t $(IMAGE):$(EFFECTIVE_VERSION) .
