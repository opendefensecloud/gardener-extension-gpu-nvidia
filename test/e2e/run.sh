#!/usr/bin/env bash
# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0
#
# Creates a kind cluster that is the seed and the shoot, installs the extension in it, and runs the tests in this
# directory. The job e2e in .github/workflows/ci.yaml builds the image first.
#
# No GPU is needed. The driver pod asks for the driver of the runner's kernel, which doesn't exist, and the extension
# has to report that.

# This ends the script unless it runs in CI.
# shellcheck source=test/e2e/lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

image=gardener-extension-gpu-nvidia:amd64
extension=gardener-extension-gpu-nvidia
extension_namespace="extension-gpu-nvidia"
control_plane_namespace=shoot--e2e--gpu
manifests=test/e2e/manifests
worker="$cluster-worker"

diagnose() {
  show "Extension" kubectl --namespace "$control_plane_namespace" get extensions.extensions.gardener.cloud --output yaml
  show "ManagedResource" kubectl --namespace "$control_plane_namespace" get managedresources.resources.gardener.cloud --output yaml
  show "ClusterPolicy" kubectl get clusterpolicies.nvidia.com --output yaml
  show "Kubelet of $worker" docker exec "$worker" journalctl --unit kubelet --no-pager --lines 200
  show_cluster "$extension_namespace" "$control_plane_namespace" gpu-operator
}

installer="$(awk '$1 == "installer:" {gsub(/"/, "", $2); print $2}' pkg/osversions/versions.yaml)"
driver="$(awk '$1 == "driver:" {gsub(/"/, "", $2); print $2}' pkg/osversions/versions.yaml)"
os_version="$(awk '$2 == "os:" {print $3; exit}' pkg/osversions/versions.yaml)"
: "${installer:?}" "${driver:?}" "${os_version:?}"

# The nodes have the kernel of the runner. A driver for it would load a kernel module there, so make sure that there is
# none.
driver_repository="gardenlinux/gardenlinux-nvidia-installer/$installer/driver"
driver_tag="$driver-$(uname -r)-gardenlinux0"
driver_image="ghcr.io/$driver_repository:$driver_tag"
token="$(curl --fail --silent --show-error --retry 5 "https://ghcr.io/token?scope=repository:$driver_repository:pull" | jq --exit-status --raw-output .token)"
status="$(curl --silent --show-error --retry 5 --output /dev/null --write-out '%{http_code}' \
  --header "Authorization: Bearer $token" \
  --header 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
  "https://ghcr.io/v2/$driver_repository/manifests/$driver_tag")"
if [[ "$status" != 404 ]]; then
  echo "The image $driver_image must not exist, but the registry answers with status $status instead of 404." >&2
  exit 1
fi
echo "The driver image $driver_image doesn't exist, as it should be."

# This also downloads the module that has the CRDs.
go test -c -tags e2e -o "$work/e2e.test" ./test/e2e
gardener_directory="$(go list -m -f '{{.Dir}}' github.com/gardener/gardener)"
gardener_version="$(go list -m -f '{{.Version}}' github.com/gardener/gardener)"

create_cluster <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
- role: worker
YAML

# Make the worker node look like Garden Linux, for Node Feature Discovery and for the kubelet. Both read
# /etc/os-release, which is a link to the other file on kind's nodes. Like the real file, this one has no VERSION_ID, so
# the label for it can only come from our own rule.
docker exec --interactive "$worker" sh -c 'cat > /usr/lib/os-release && ln -sf ../usr/lib/os-release /etc/os-release' <<EOF_OS_RELEASE
ID=gardenlinux
ID_LIKE=debian
NAME="Garden Linux"
PRETTY_NAME="Garden Linux $os_version"
IMAGE_VERSION=$os_version
GARDENLINUX_VERSION=$os_version
EOF_OS_RELEASE
docker exec "$worker" systemctl restart kubelet
kubectl wait "node/$worker" --for=jsonpath='{.status.nodeInfo.osImage}'="Garden Linux $os_version" --timeout=2m
kubectl wait nodes --all --for=condition=Ready --timeout=2m

# The labels that Gardener sets, and the one that Node Feature Discovery sets if there is an NVIDIA device.
kubectl label node "$worker" \
  worker.gardener.cloud/pool=gpu \
  worker.gardener.cloud/system-components=true \
  node.kubernetes.io/instance-type=one-gpu \
  feature.node.kubernetes.io/pci-10de.present=true

for crd in extensions.gardener.cloud_clusters extensions.gardener.cloud_extensions resources.gardener.cloud_managedresources; do
  kubectl create --filename "$gardener_directory/example/seed-crds/10-crd-$crd.yaml"
done
kubectl wait customresourcedefinitions --all --for=condition=Established --timeout=1m
kubectl create --filename "$manifests/seed.yaml"

# The extension reaches the shoot with this Secret, from inside of the cluster.
cp "$KUBECONFIG" "$work/shoot-kubeconfig"
kubectl --kubeconfig "$work/shoot-kubeconfig" config set-cluster "kind-$cluster" --server=https://kubernetes.default.svc
kubectl --namespace "$control_plane_namespace" create secret generic gardener --from-file=kubeconfig="$work/shoot-kubeconfig"

kind load docker-image "$image" --name "$cluster"
helm install "$extension_namespace" "charts/$extension" --namespace "$extension_namespace" \
  --set image.repository="${image%:*}" \
  --set image.tag="${image#*:}" \
  --set vpa.enabled=false \
  --set gpuNodeDeadline=1m \
  --set gardener.version="$gardener_version"
kubectl --namespace "$extension_namespace" rollout status "deployment/$extension" --timeout=3m
kubectl wait "mutatingwebhookconfiguration/$extension" --for=create --timeout=1m
kubectl wait "mutatingwebhookconfiguration/$extension" --for=jsonpath='{.webhooks[0].clientConfig.caBundle}' --timeout=1m

# The resource manager always starts its webhook server, but nothing calls it here.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=gardener-resource-manager -keyout "$work/tls.key" -out "$work/tls.crt"
kubectl --namespace "$control_plane_namespace" create secret tls gardener-resource-manager-server --key "$work/tls.key" --cert "$work/tls.crt"
# The API server refuses the Deployment as long as it can't reach our webhook, which may take some seconds.
for attempt in {1..12}; do
  if sed "s/\${GARDENER_VERSION}/$gardener_version/" "$manifests/resource-manager.yaml" | kubectl apply --filename -; then
    break
  elif [[ "$attempt" -eq 12 ]]; then
    exit 1
  fi
  sleep 5
done
kubectl --namespace "$control_plane_namespace" rollout status deployment/gardener-resource-manager --timeout=3m

cd test/e2e
E2E_KUBECONFIG="$KUBECONFIG" E2E_DRIVER_IMAGE="$driver_image" "$work/e2e.test" -ginkgo.v -ginkgo.timeout=25m
