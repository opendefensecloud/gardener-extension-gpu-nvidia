#!/usr/bin/env bash
# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0
#
# Creates a kind cluster with NVIDIA's mock GPUs and runs the test in this directory. The steps are from
# https://github.com/NVIDIA/k8s-test-infra/blob/v0.10.0/docs/guides/gpu-operator.md.

# This ends the script unless it runs in CI.
# shellcheck source=test/e2e/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"

# Both are version 0.10.0.
nvml_mock_chart=oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock@sha256:7c761d22076a747f86a7cd3105412953b50b0c2184606d141d2b098463db30b8
nvml_mock_image_digest=sha256:3edba6cdd483537fef97a1212dbaa93061366d36b21abd387434e3a7bc70448d

diagnose() {
  show "ClusterPolicy" kubectl get clusterpolicies.nvidia.com --output yaml
  show_cluster mokka gpu-operator
}

go test -c -tags e2e -o "$work/mockgpu.test" ./test/e2e/mockgpu

create_cluster <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
YAML
kubectl wait nodes --all --for=condition=Ready --timeout=2m
# Our settings send the operator to nodes with this label. Gardener sets it.
kubectl label nodes --all worker.gardener.cloud/system-components=true

# Four NVIDIA T4, the smallest profile. The default one also simulates a fast network between nodes.
helm install nvml-mock "$nvml_mock_chart" --namespace mokka --create-namespace \
  --set gpu.profile=t4 --set image.digest="$nvml_mock_image_digest" --wait --timeout 3m
kubectl --namespace mokka rollout status daemonset/nvml-mock --timeout=2m

cd test/e2e/mockgpu
E2E_KUBECONFIG="$KUBECONFIG" "$work/mockgpu.test" -ginkgo.v -ginkgo.timeout=12m
