# Gardener extension for NVIDIA GPUs

This [Gardener](https://gardener.cloud) extension gives shoots working NVIDIA GPUs. When a Shoot names the extension and has a worker pool with GPUs, it installs what pods need to use them: driver, container toolkit, device plugin and metrics exporter. The user of the shoot installs nothing. If a node can't offer its GPUs, the Shoot's status says so and names the likely cause.

To do that, it installs NVIDIA's [GPU Operator](https://github.com/NVIDIA/gpu-operator) with fixed settings, and takes the driver from the ready-made images of the [Garden Linux NVIDIA installer](https://github.com/gardenlinux/gardenlinux-nvidia-installer).

> [!WARNING]
> **This extension is new.** With real GPUs, only v0.1.0 has run so far, in one Gardener landscape. Nobody has confirmed yet that the last GPU worker pool can be removed from a running shoot there. The automated tests have neither GPUs nor a gardenlet. Try the extension on a shoot that nobody depends on first.

## Requirements

| What | Requirement |
|---|---|
| Gardener | gardenlet v1.156.1 or newer. This is the version that the extension is built and tested with, and Gardener's [version skew policy](https://github.com/gardener/gardener/blob/v1.156.1/docs/deployment/version_skew_policy.md#supported-gardener-extension-versions) asks for a gardenlet that is at least as new. The chart refuses to install on older ones. Older releases of the extension accept older gardenlets, see their README. |
| Garden | Managed by [gardener-operator](https://github.com/gardener/gardener/blob/v1.156.1/docs/concepts/operator.md), because the registration uses its `Extension` resource. |
| Kubernetes version of the shoot | 1.35 to 1.37 |
| GPU nodes | Garden Linux on amd64, in one of the [versions with a driver image](pkg/osversions/versions.yaml) |
| CloudProfile | The machine type has its number of GPUs in the field `gpu`. The machine image is called `gardenlinux`, and its version is the one of Garden Linux, such as 2150.19.0. |
| Network | The seed can pull from `ghcr.io`, and the nodes of the shoot from `ghcr.io`, `nvcr.io` and `registry.k8s.io`. |

Self-hosted shoots (`gardenadm bootstrap`) aren't supported. The extension adds an argument to the shoot's gardener-resource-manager, and theirs would crash with it.

## Register the extension

You need access to the garden's runtime cluster. Set `version` to the [release](https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/releases) that you want to install:

```sh
version=v0.2.0
curl --fail --location --remote-name "https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/releases/download/$version/extension.yaml"
kubectl apply --filename extension.yaml
```

The file refers to the Helm chart by its digest, and the chart refers to the image by its digest. To check the file before you apply it, see [Verify the signatures](#verify-the-signatures). To update, apply the file of a newer release.

Gardener installs the extension on a seed when the first Shoot there names it, so at first there is no pod. If the installation fails, `kubectl get extop extension-gpu-nvidia --output yaml` in the runtime cluster shows why, in the condition `ControllerInstallationsHealthy`. But this doesn't show if the pods of the extension [can't start](#in-operation), neither after the installation nor after an update.

You can change the [values of the chart](charts/gardener-extension-gpu-nvidia/values.yaml), for example the replicas, the resources, the log level, or how long a GPU node may take until the Shoot reports a problem:

```yaml
spec:
  deployment:
    extension:
      values:
        gpuNodeDeadline: 30m
```

Keep these values in your own copy of `extension.yaml`. For an update, only take over the new `ref`, because the file of the new release doesn't have your values and applying it would remove them.

The registration doesn't set `autoEnable`. Better leave it that way: during an outage of this extension, gardenlet can neither reconcile nor delete the shoots that use it. With `autoEnable`, that would be every shoot with workers.

## Use it in a shoot

The Shoot has to name the extension. It has no settings, so don't set a `providerConfig`: the shoot would fail to reconcile until you remove it.

```yaml
apiVersion: core.gardener.cloud/v1beta1
kind: Shoot
spec:
  extensions:
  - type: gpu-nvidia
  provider:
    workers:
    - name: gpu
      machine:
        type: example-gpu # a machine type with GPUs
        architecture: amd64
        image:
          name: gardenlinux
          version: 2150.19.0
```

[example/shoot.yaml](example/shoot.yaml) is a complete Shoot. A pod then requests a GPU like this:

```yaml
resources:
  limits:
    nvidia.com/gpu: 1
```

## How the Shoot shows problems

The extension reports to two conditions of the Shoot. A problem that may still resolve itself is `Progressing` for up to 15 minutes and then `False`. The extension reports all others as `False` at once.

If the extension reports `False`, Gardener puts `Extension extension (<namespace>/gpu-nvidia) reports failing health check:` in front of the text. The Shoot can still show `Progressing` for some minutes first. How long depends on `conditionThresholds` in the gardenlet's configuration: in Gardener's chart, it is 1 minute for `SystemComponentsHealthy` and 5 minutes for `EveryNodeReady`. So look for this text and not only at the status.

**`EveryNodeReady`** says whether every GPU node offers all its GPUs. The 15 minutes start when the node is ready. Examples:

> Waiting up to 15m until all GPUs are available. Node gpu-1 in worker pool gpu offers 0 of 1 GPUs.

> Not all GPUs were available within 15m. Node gpu-1 in worker pool gpu offers 0 of 1 GPUs. The image ghcr.io/gardenlinux/gardenlinux-nvidia-installer/1.31.0/driver:580-6.18.70-cloud-amd64-gardenlinux0 of its driver pod can't be pulled (ImagePullBackOff).

**`SystemComponentsHealthy`** says whether the GPU Operator is installed and can serve all GPU worker pools. Examples:

> This version of the extension knows no driver for the Garden Linux version of these worker pools: gpu (2150.16.0). It knows drivers for 2150.19.0, …

> GPU nodes need Garden Linux on amd64, so these worker pools can't use their GPUs: gpu (ubuntu on amd64).

> The GPU Operator isn't installed, because the shoot has objects of another GPU Operator or of Node Feature Discovery: Namespace gpu-operator. Remove them, or set disabled: true for the extension gpu-nvidia in the Shoot to keep them.

After you have removed such objects, the next reconciliation of the Shoot installs the operator. To start it at once, annotate the Shoot with `gardener.cloud/operation=reconcile`.

The status doesn't show everything. It misses:

- a container runtime that breaks later while the node still offers its GPUs
- a failing metrics exporter, feature discovery or validator, as long as the node offers its GPUs
- nodes of worker pools whose machine type is missing from the CloudProfile
- for up to 15 minutes while a GPU node loads its driver: other failures in `EveryNodeReady`, such as missing nodes

## What operators must know

### Security and licence

- **"No known vulnerabilities" only covers our own image.** The NVIDIA images that it installs have known findings. In a scan on 2026-12-30, the images of the GPU Operator, container toolkit, device plugin and metrics exporter had 40 to 53 findings of high severity each.
- **The driver images are unsigned, and the GPU Operator can't pin them by digest** in this mode. They run privileged on the GPU nodes. This repo records their digests and checks them every day, so we notice a change, but nothing prevents it.
- **NVIDIA doesn't list Garden Linux as supported,** and calls ready-made drivers a preview feature.
- **The driver has NVIDIA's own licence.** This repo only refers to the images. If you offer GPU nodes to others, check the terms.

### When it applies

- **A GPU worker pool gets no driver and no warning** if the Shoot doesn't name the extension, or sets `disabled: true` for it.
- **Every machine type with `gpu` above 0 counts as NVIDIA.** GPUs that are attached separately on GCP, such as a T4 on an N1 machine, aren't detected.
- **All GPU worker pools of a shoot need Garden Linux on amd64.** The operator reads the operating system from one node and uses it for all, so don't mix them with others.
- **An existing GPU Operator or Node Feature Discovery (NFD), their leftover CRDs, a namespace called `gpu-operator`, or a RuntimeClass called `nvidia`, `nvidia-cdi` or `nvidia-legacy`** block the installation until somebody removes them. If you want to keep your own operator, don't name this extension in the Shoot, or set `disabled: true` for it. Both have the same effect, unless the landscape sets `autoEnable`. Then, only `disabled: true` works.
- **Don't offer an OS image before its driver image exists** and a release of this extension lists it. Otherwise, an OS update takes the GPUs away from running workloads.

### In operation

- **Gardener's health checks leave out the pods of the extension, so set up your own alert** on every seed. The expression `kube_deployment_status_replicas_unavailable{deployment="gardener-extension-gpu-nvidia"} > 0` finds an outage if it holds for 15 minutes and Prometheus has the metrics of kube-state-metrics. It also finds an update whose new pods don't start, while the old ones keep running. Without the alert, an outage only shows after 5 minutes in the shoots that use the extension, as conditions with the status `Unknown`. This is the price for limiting an outage to the shoots that use the extension. Up to v0.1.0, Gardener's health check covered these pods. If they weren't healthy, neither was the seed, and then gardenlet doesn't reconcile or delete any shoot on it, not even those without GPUs.
- **The namespace `gpu-operator` belongs to the extension.** When the last GPU worker pool goes, the operator and this namespace are deleted, with everything that somebody else put there. Its CRDs stay on purpose, and labels of NFD may stay on nodes.
- **If the first installation never succeeded,** for example because an admission policy refuses it, removing the extension leaves behind what was already created. Delete the namespace `gpu-operator` and the objects whose annotation `resources.gardener.cloud/origin` ends in `/extension-gpu-nvidia` by hand.
- **An update of the operator restarts the toolkit and the device plugin** on all GPU nodes when the shoot is reconciled next. The driver itself stays until a node is replaced, so a fix in the driver needs new nodes.
- **Deleting a driver pod by hand** evicts the GPU workloads on its node.
- **A starting driver pod removes the cordon** from its node, no matter who set it. Use a taint to keep pods away.
- **Nothing collects the GPU metrics.** The exporter runs, but Gardener's monitoring doesn't read it.

## Verify the signatures

The release workflow signs the image and the chart. These commands check the chart that `extension.yaml` installs, so run them where you have [downloaded that file](#register-the-extension) and before you apply it. You need [cosign](https://github.com/sigstore/cosign) 3 and the [GitHub CLI](https://cli.github.com). `gh` needs a login (`gh auth login`). If it can't read the image or the chart, log in to `ghcr.io`, too. Set `version` to the release that the file comes from:

```sh
version=v0.2.0
repo=opendefensecloud/gardener-extension-gpu-nvidia
identity="https://github.com/$repo/.github/workflows/release.yaml@refs/tags/$version"
chart="$(sed -n 's/^ *ref: //p' extension.yaml)"

# The signature of the chart
cosign verify \
  --certificate-identity "$identity" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  "$chart"

# Where it was built
gh attestation verify "oci://$chart" --repo "$repo" --cert-identity "$identity"
```

This also covers the image, because the signed chart names it by its digest. But `extension.yaml` itself isn't signed, so read it, too. It should have a single object, the `Extension`, with one `ref` and without `values`, except for those that you have added.

The notes of each release have the commands for the image and for its list of components (SBOM).

## Development

The [design](docs/superpowers/specs/2026-12-30-gpu-extension-design.md) explains how the extension works and why.

### Run the tests

These run on your machine. They need Go, and `make chart` needs Helm. None of them contacts a cluster.

```sh
make test
make lint
make vuln
make chart
```

The integration tests start a Kubernetes API server, and the tests on [kind](https://kind.sigs.k8s.io) start a whole cluster. Both only run in GitHub Actions, for every pull request, and refuse to start elsewhere.

### Take new versions

Once a day, the workflow [Daily update](.github/workflows/updates.yaml) looks for new versions. Its schedule says 03:43 UTC, but GitHub can start it many hours later. It opens a pull request for each kind, and says in it what to check before the merge. It waits until a version is two days old, except for Go, kubectl and the test API server, because their sources name no date. For `govulncheck`, it counts from the commit.

| Branch | What is new |
|---|---|
| `bot/driver` | Driver images and the Garden Linux versions that have one, from a new [installer](https://github.com/gardenlinux/gardenlinux-nvidia-installer/releases) |
| `bot/gpu-operator` | NVIDIA's chart |
| `bot/gardener` | Gardener's library with all Go modules. **It raises the oldest supported gardenlet.** |
| `bot/go` | The patch version of Go |
| `bot/tools` | The tools in [hack/tools.env](hack/tools.env) |

[Dependabot](.github/dependabot.yml) does the same for GitHub Actions and the base image of our image.

- **CI waits for you.** Somebody with write access has to select "Approve workflows to run" in the pull request, also after each change of the branch. GitHub demands this for pull requests of a workflow.
- **Nothing reaches a landscape before you [publish a release](#publish-a-release).** A new driver is urgent if landscapes wait for a Garden Linux version.
- **To turn an update down,** close its pull request. It comes back with the next version.
- **To change an update,** push to its branch. From then on, the workflow leaves the branch alone, until the pull request is merged.
- **What a person must decide** is in the issue "Daily update: a person must decide", for example failed checks or a newer driver branch. It closes itself when nothing is left.
- **If a run has failed,** start a new one instead of running its failed jobs again.
- **The workflow needs a setting of the repo:** "Allow GitHub Actions to create and approve pull requests".

You can also run a check yourself. This changes the files in your working tree and prints what to look at. The names are the ones of the branches:

```sh
go run ./hack/updates compute driver
```

These need a person, and nothing tells you about the last two:

- **Another driver branch:** change `driver` in [pkg/osversions/versions.yaml](pkg/osversions/versions.yaml), and the same number in `pkg/osversions/osversions_test.go` and `pkg/gpuoperator/render_test.go`. Then run `go run ./hack/osversions`, `go test ./pkg/gpuoperator -update` and `make test`.
- **Another major version of Garden Linux:** change `osPrefix` in `hack/osversions/main.go`.
- **The mock GPU in `test/e2e/mockgpu`:** its settings come from a guide, which can change with every version.
- **The Debian version of the base image** (`static-debian13` in the `Dockerfile`), and the runner `ubuntu-24.04` in [ci.yaml](.github/workflows/ci.yaml).

### Allow an exception for a known vulnerability

Every known vulnerability in our image fails CI, the release and the daily scan. If one doesn't affect the image, add it to [.grype.yaml](.grype.yaml) with an expiry date and the reason. `go run ./hack/release exceptions` checks the file. It also refuses other settings, because they could hide findings. The release notes list the exceptions.

### Publish a release

Releases depend on these settings of the repo:

- Rulesets protect `main` and the tags `v*`. Changes to `main` need a pull request that passes CI. Only admins of the repo can create a release tag, and nobody can move or delete one. The release workflow refuses a tag that isn't on `main`, but it comes from the tagged commit itself, so an admin could remove this check there and get a valid signature.
- Anybody with write access can still change the files of a GitHub Release, and push to the packages with a workflow on a branch. That doesn't give them the signature of a release, but not everybody checks it. So only give write access to people whom you trust with releases.
- Private vulnerability reporting is on. [SECURITY.md](SECURITY.md) sends people there.

For each release:

1. Check the texts that depend on it. `hack/release/main_test.go` and `charts/gardener-extension-gpu-nvidia/chart_test.go` test some of them, too:
   - the warning about what has run with real GPUs, both in this README and in [hack/release/notes.md](hack/release/notes.md)
   - the version in the commands of this README and in [example/extension.yaml](example/extension.yaml)
   - the titles of the pull requests since the last release, because GitHub lists them in the release notes
2. Push a tag on `main`, for example `v0.1.0`, or `v0.1.0-rc.1` for a pre-release. [release.yaml](.github/workflows/release.yaml) does the rest. If it fails after it has pushed an image or a chart, or if the fix needs a new commit, use a new tag.
3. Raise the `-dev` version in `VERSION`, and in `Chart.yaml` and `values.yaml` of the chart.

GitHub disables the [daily scan](.github/workflows/scan.yaml) and the [daily update](.github/workflows/updates.yaml) after 60 days without activity in the repo. Somebody then has to switch them on again.

## Security

[SECURITY.md](SECURITY.md) says how to report a vulnerability.

## Licence

[Apache-2.0](LICENSE). [NOTICE.md](NOTICE.md) lists what comes from other projects. The NVIDIA driver isn't part of this repo and has its own licence.
