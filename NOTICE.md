# Notice

This project is licensed under [Apache-2.0](LICENSE). It contains parts of other projects, which have the same licence.

## Embedded charts

`pkg/gpuoperator/gpu-operator-v26.7.3.tgz` is the unchanged chart from NVIDIA's Helm repository `https://helm.ngc.nvidia.com/nvidia`. The binary of this extension contains it. It has a second chart inside:

| Chart | Version | Copyright | Licence |
|---|---|---|---|
| [NVIDIA GPU Operator](https://github.com/NVIDIA/gpu-operator) | v26.7.3 | NVIDIA CORPORATION | [Apache-2.0](https://github.com/NVIDIA/gpu-operator/blob/v26.7.3/LICENSE) |
| [Node Feature Discovery](https://github.com/kubernetes-sigs/node-feature-discovery) | 0.20.1 | The Kubernetes Authors | [Apache-2.0](https://github.com/kubernetes-sigs/node-feature-discovery/blob/v0.20.1/LICENSE) |

`pkg/gpuoperator/testdata/golden.yaml` is generated from these charts.

## Copied code

The header of each file says what was changed.

| Files | Copied from | Copyright |
|---|---|---|
| `cmd/gardener-extension-gpu-nvidia/main.go`, `app/app.go` and `app/options.go` below it, and `deployment.yaml`, `poddisruptionbudget.yaml`, `service.yaml` and `vpa.yaml` in `charts/gardener-extension-gpu-nvidia/templates` | [gardener-extension-registry-cache](https://github.com/gardener/gardener-extension-registry-cache) | Contributors to the Gardener project |
| `charts/gardener-extension-gpu-nvidia/templates/rbac.yaml` and `example/extension.yaml` | [gardener-extension-shoot-agent-sandbox](https://github.com/gardener/gardener-extension-shoot-agent-sandbox) | Contributors to the Gardener project |
| The rule for Node Feature Discovery in `pkg/gpuoperator/values.go` | `helm/gpu-operator-values.yaml` in [gardenlinux-nvidia-installer](https://github.com/gardenlinux/gardenlinux-nvidia-installer) 1.30.0 | 2020-2026 SAP SE or an SAP affiliate company and Gardenlinux contributors |
| `test/e2e/mockgpu/values.yaml`, only used in tests | `docs/guides/with-gpu-operator/gpu-operator-values.yaml` in [k8s-test-infra](https://github.com/NVIDIA/k8s-test-infra) v0.10.0 | NVIDIA CORPORATION |

## Not included

This project only refers to the container images that it installs in a shoot. They have their own licences. The NVIDIA driver is under a licence of NVIDIA, not under Apache-2.0.
