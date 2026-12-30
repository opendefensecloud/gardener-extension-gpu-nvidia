#!/usr/bin/env bash
# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0
#
# Creates a kind cluster with NVIDIA's mock GPUs and runs the test in this directory. The steps are from
# https://github.com/NVIDIA/k8s-test-infra/blob/v0.10.0/docs/guides/gpu-operator.md.

# This ends the script unless it runs in CI.
# shellcheck source=test/e2e/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/../lib.sh"

nvml_mock_version=0.10.0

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
helm install nvml-mock oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock --version "$nvml_mock_version" \
  --namespace mokka --create-namespace --set gpu.profile=t4 --wait --timeout 3m
kubectl --namespace mokka rollout status daemonset/nvml-mock --timeout=2m

cd test/e2e/mockgpu
E2E_KUBECONFIG="$KUBECONFIG" "$work/mockgpu.test" -ginkgo.v -ginkgo.timeout=12m
