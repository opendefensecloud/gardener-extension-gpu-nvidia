# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0
#
# What run.sh and mockgpu/run.sh share. They source this file before they do anything else, and continue in the root of
# the repository.
#
# shellcheck shell=bash

set -euo pipefail

if [[ "${CI:-}" != "true" ]]; then
  echo 'This script creates a Kubernetes cluster and only runs in CI, where the environment variable CI is "true".' >&2
  exit 1
fi

kind_version=v0.33.0
kind_sha256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
# From the release notes of this version of kind. The integration tests use Kubernetes 1.37.
node_image=kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed
kubectl_version=v1.36.8
kubectl_sha256=ce77dd448bc306a1dee7b5913fa805b2dd1d6039340b8032b17be1b1c0c79f4d

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

cluster=e2e
work="$(mktemp --directory)"
# kind, kubectl and Helm only use this new file, never the default kubeconfig.
export KUBECONFIG="$work/kubeconfig"
export PATH="$work/bin:$PATH"

# finish runs when the script ends. The script that sources this file defines diagnose.
finish() {
  local status=$?
  trap - EXIT
  set +e
  if [[ -s "$KUBECONFIG" ]]; then
    if [[ "$status" -ne 0 ]]; then
      diagnose
    fi
    kind delete cluster --name "$cluster"
  fi
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT

# install_tool downloads a program and checks its digest.
install_tool() {
  local name="$1" url="$2" sha256="$3"
  mkdir -p "$work/bin"
  curl --fail --silent --show-error --location --retry 5 --retry-all-errors --output "$work/bin/$name" "$url"
  echo "$sha256  $work/bin/$name" | sha256sum --check
  chmod +x "$work/bin/$name"
}

# create_cluster installs kind and kubectl, and creates the cluster from the configuration in stdin.
create_cluster() {
  install_tool kind "https://github.com/kubernetes-sigs/kind/releases/download/$kind_version/kind-linux-amd64" "$kind_sha256"
  install_tool kubectl "https://dl.k8s.io/release/$kubectl_version/bin/linux/amd64/kubectl" "$kubectl_sha256"
  # All nodes share the limits of the runner, see "too many open files" in the known issues of kind.
  sudo sysctl --write fs.inotify.max_user_instances=8192 fs.inotify.max_user_watches=524288
  kind create cluster --name "$cluster" --image "$node_image" --kubeconfig "$KUBECONFIG" --config - --wait 3m
}

# show prints the output of a command under a heading that can be folded in the log of GitHub.
show() {
  local title="$1"
  shift
  echo "::group::$title"
  "$@" 2>&1
  echo "::endgroup::"
}

# show_cluster prints the state of the cluster and the logs of all pods in the given namespaces. Never print Secrets.
show_cluster() {
  local namespace pod
  show "Nodes" kubectl get nodes --output wide --show-labels
  show "Pods" kubectl get pods --all-namespaces --output wide
  show "Workloads" kubectl get deployments,daemonsets --all-namespaces --output wide
  show "Events" kubectl get events --all-namespaces --sort-by=.lastTimestamp
  for namespace in "$@"; do
    for pod in $(kubectl --namespace "$namespace" get pods --output name); do
      show "Log of $pod in $namespace" \
        kubectl --namespace "$namespace" logs "$pod" --all-containers --ignore-errors --prefix --tail=500
    done
  done
}
