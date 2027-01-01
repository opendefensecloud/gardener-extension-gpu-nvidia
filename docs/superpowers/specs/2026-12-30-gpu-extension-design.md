# Design: Gardener extension for NVIDIA GPUs

Status: approved by the maintainer on 2026-12-30.

This design builds on the [handover](../../handoffs/2026-12-30-gpu-extension-handover.md) and answers its nine open decisions. Where the two differ, this document applies.

The claims about Gardener, the GPU Operator and the driver installer were checked by reading the source code of the pinned versions. When this was written, nothing had run on a cluster or a GPU node. The [README](../../../README.md) says what has been tested since. Points marked *(inferred)* follow from code but were not observed. Points marked *(author's call)* were not discussed with the maintainer and are open to correction.

## Intent

When a Shoot names this extension and has a worker pool with NVIDIA GPUs, the platform installs what pods need to use them: driver, container toolkit, device plugin and metrics exporter. The user of the shoot installs nothing. If a node can't offer its GPUs, the Shoot's status says so and names the likely cause.

### Goals

- A pod that requests `nvidia.com/gpu: 1` runs `nvidia-smi` in a new shoot with one GPU node.
- A broken or missing driver appears in the Shoot's conditions, with the node and the likely reason.
- Losing the last GPU pool, hibernation, control plane migration and shoot deletion all work without manual steps.
- A public, signed release: extension image and Helm chart on `ghcr.io`, tagged on GitHub Releases.
- Our own image is as small as practical and has no known CVE when it is released.

### Not in version 1

- User settings (`providerConfig`), collecting GPU metrics, and GPU sharing (MIG, time slicing).
- Operating systems other than Garden Linux, and arm64 GPU nodes. There are no driver images for them.
- GPUs from other vendors.
- Preventing an OS update to a version without a driver. The landscape does that before it offers an OS image.

### What would make this a failure

- An outage of this extension blocks shoots that don't name it.
- The extension overwrites or deletes something a tenant installed.
- The Shoot is reported unhealthy for weeks although its GPUs work, so that people learn to ignore the status.

## Decisions

Settled with the maintainer on 2026-12-30.

| # | Question | Decision |
|---|---|---|
| 1 | How is it switched on? | The Shoot names the extension in `spec.extensions`. The released registration leaves `autoEnable` out. |
| 2 | The last GPU pool goes | Remove the operator at once and keep its 8 CRDs. |
| 3 | The shoot already has a GPU Operator or NFD | Install nothing, report the Shoot as unhealthy, and check again at every reconcile. |
| 4 | When is the Shoot unhealthy? | When a node in a GPU pool doesn't offer all its GPUs within 15 minutes, or when the operator is stuck. |
| 5 | No driver image for a pool's OS version | Report it at once and let the change through. |
| 6 | Which pools count as NVIDIA? | Every machine type with `gpu` above 0. |
| 7 | Extension type | `gpu-nvidia` |
| 8 | User settings | None. A `providerConfig` that is set leads to an error. |
| 9 | GPU metrics | The exporter runs, nothing collects from it. |

Decision 1 matters because gardenlet refuses to reconcile or delete a shoot while an extension it uses is unhealthy. With `autoEnable`, an outage of this extension would block every shoot that has workers. A landscape can still switch `autoEnable` on in its own registration; the code is the same.

That alone isn't enough, which was only noticed after v0.1.0: the objects of an extension also count for the condition `SeedSystemComponentsHealthy` of the seed, and while that isn't `True`, gardenlet reconciles and deletes no shoot on the seed at all. So since v0.2.0, our Deployment has the annotation `resources.gardener.cloud/skip-health-check`. Three consequences:

- Gardener no longer shows an outage at the seed or the registration, only as `Unknown` in the shoots that use the extension. It doesn't show at all if an update fails while the old pods keep running. Operators need their own alert.
- During an outage, gardenlet starts to reconcile a shoot that uses the extension and fails at the resource manager, because our webhook doesn't answer. The API server may already have been updated by then. The rest follows when the extension is back.
- gardenlet no longer waits for our pods before it deploys the first shoot that uses the extension. If our webhook isn't there yet, the shoot's resource manager gets no argument. The lifecycle controller notices that and fails, and gardenlet deploys the resource manager again when it retries.

## Approaches

| Approach | Trade-off |
|---|---|
| **A. Our own small extension that embeds NVIDIA's chart (chosen)** | Gardener provides repair, status, hibernation and clean deletion. Costs one webhook, because Gardener's resource manager only manages a few fixed namespaces in a shoot. |
| B. Build on the prototype `gardener-extension-ai-acceleration` | It already installs the operator. But it has no releases, targets Gardener v1.136, its webhook covers every shoot of a seed, and its health check would report failures that aren't there. |
| C. Install the operator into `kube-system` | Needs no webhook. But `kube-system` has a deny-all NetworkPolicy, and the operator's Role would give it access to all Secrets there. |
| D. Install the chart per shoot with Helm or GitOps | No extension to build. But somebody has to run it for every shoot, and hibernation, deletion and the Shoot's status aren't covered. |

A was settled in the handover, before this design.

## Pinned versions

| Component | Version |
|---|---|
| GPU Operator chart | v26.7.3 |
| Driver branch | 580 |
| Garden Linux NVIDIA installer | 1.31.0 |
| `github.com/gardener/gardener` and `.../pkg/apis` | v1.156.1, both required explicitly |
| Go | 1.27.5 |
| Shoot Kubernetes versions | 1.35 to 1.37 |
| Oldest supported gardenlet | v1.156.1, the version of `gardener/gardener` above. v0.1.0 still accepts v1.147.0. |

Requiring only `gardener/gardener` resolves `pkg/apis` to v1.154.0, and the build fails. Gardener's version skew policy doesn't allow an extension that uses a newer version of its library than the gardenlet, so the chart must refuse to install on older ones. Before v1.147.0, it couldn't work at all, because the resource manager doesn't know the argument that our webhook adds.

## Parts

| Part | Task |
|---|---|
| GPU pool detection | Pure function over the `Cluster` resource. Returns the GPU pools, which of them are supported and why not, and pools whose machine type is unknown. Used by the lifecycle controller and the health checks. |
| Renderer | Turns the embedded chart, our values, the 8 CRDs and the namespace into the content of one ManagedResource. |
| Foreign installation check | Finds a GPU Operator or NFD in the shoot that isn't ours. Used by the lifecycle controller and the health checks. |
| Lifecycle controller | Implements the actuator for the `Extension` resource. |
| Webhook | Lets the shoot's resource manager manage the `gpu-operator` namespace. |
| Health checks | Report to the Shoot conditions `EveryNodeReady` and `SystemComponentsHealthy`. |
| Deployment chart and registration | Install the extension on a seed. |

The structure follows [gardener-extension-registry-cache](https://github.com/gardener/gardener-extension-registry-cache), which already builds against Gardener v1.156.1. The lifecycle logic and the deployment chart follow [gardener-extension-shoot-agent-sandbox](https://github.com/gardener/gardener-extension-shoot-agent-sandbox). Code copied from either keeps its Apache-2.0 header.

## GPU pool detection

- A pool is a **GPU pool** if its machine type has `gpu` above 0 in the CloudProfile.
- A GPU pool is **supported** if its image is `gardenlinux` and its architecture is `amd64`.
- The **OS version is listed** if this release knows a driver image for it. An unlisted version is reported, but doesn't make a pool unsupported.
- A machine type that is missing from the CloudProfile is **unknown**. It never causes an installation or a removal, because deleting an old machine type from the CloudProfile would otherwise remove the operator from running GPU nodes. It is logged, and its nodes aren't checked *(author's call)*.

GPUs attached separately on GCP, such as a T4 on an N1 machine, aren't detected, because the machine type has `gpu: 0`.

The list of OS versions is a data file that maps each Garden Linux version to its kernel and the digest of its driver image. It is compiled into the binary, so a new OS version needs a new release of this extension. A script generates the file. CI checks every entry in the registry, because installer releases have listed versions without having their images. Landscapes can use the same file to decide which OS images to offer.

## Lifecycle

### Reconcile

The steps run in this order:

1. **Hibernation:** if `spec.hibernation.enabled` is set, do nothing. Waking up triggers another reconcile before nodes come back.
2. **`providerConfig` is set:** return an error with the code for configuration problems *(author's call)*. The Shoot then counts as failed until someone removes the setting, which is the only fix.
3. **No supported GPU pool:** if a pool has an unknown machine type, keep an existing installation and install nothing new. Otherwise, delete our ManagedResource, don't wait, and stop.
4. **Our ManagedResource is still being deleted:** return a plain error. gardenlet retries.
5. **The resource manager lacks our namespace argument:** return a plain error. The retry redeploys it, and then the webhook adds the argument. This covers the moment right after the extension was first installed on a seed.
6. **Our ManagedResource doesn't exist yet:** look for a foreign installation. If there is one, install nothing and return success.
7. **Write the ManagedResource.** Don't wait for it to be applied or healthy *(author's call)*: a new shoot has no nodes yet, and a failed apply still reaches the Shoot's status. gardenlet reports it, or our installation check does if it reports another problem (see [Health](#health)).

Steps 4 and 5 *(author's call)* stop the Shoot's reconcile until a retry succeeds, and the user sees a failed operation for that time. Both clear up without help, unless the namespace `gpu-operator` can't terminate, for example because of a broken APIService in the shoot. The error of step 4 names the namespace. Step 4 only happens when a GPU pool returns shortly after the last one was removed.

Step 3 doesn't wait because gardenlet touches the workers only after our reconcile succeeds, and gives us 3 minutes. A GPU node that isn't responding could hold up the removal and so block the very step that replaces that node.

### Other operations

| Operation | Behaviour |
|---|---|
| Delete | Delete the ManagedResource and wait until it is gone. On shoot deletion this runs after all nodes are gone, so nothing here may depend on a running pod. |
| Force delete | Delete the ManagedResource and don't wait. |
| Migrate | Set `keepObjects` on the ManagedResource first, then delete it and wait. Without this, a control plane migration would remove the driver stack from running nodes. |
| Restore | Same as Reconcile. |

If the extension is removed from a living shoot, the resource manager loses our namespace argument before Delete runs. Deleting still works, because it reads objects live and not from the cache. Delete must therefore not update the ManagedResource first.

### Foreign installations

Gardener's resource manager doesn't check who owns an object. It would overwrite a tenant's installation and later delete it. So before the first write we look for objects that don't carry our origin annotation:

- any `ClusterPolicy` or `GPUCluster`, because the operator refuses to run both kinds in one cluster
- a Deployment in any namespace with the label `app.kubernetes.io/component=gpu-operator` or `app.kubernetes.io/name=node-feature-discovery`
- any of the 8 CRDs, including ones left behind by an earlier uninstall
- the namespace `gpu-operator` *(author's call)*, because we would otherwise take over a tenant's namespace and later delete it
- the RuntimeClasses `nvidia`, `nvidia-cdi` and `nvidia-legacy`, for example from NVIDIA's standalone device plugin. The operator would overwrite them and make our `ClusterPolicy` their owner, so they would be deleted with it. The operator's own don't have our annotation, but we recognise them by that owner.

The origin annotation has the form `[<cluster-id>:]<namespace>/<name>`. We compare namespace and name and ignore the cluster ID, because that changes with a control plane migration.

After a control plane migration, our ManagedResource is gone, but its objects are still in the shoot. So if the namespace `gpu-operator` and the `ClusterPolicy` are ours and aren't being deleted, ours counts as installed, and only what conflicts with an installation counts as foreign (see [Health](#health)). Otherwise, an NFD that a tenant has installed after ours would keep Restore from taking over our installation, and nobody would update or remove it.

We read at most 25 objects per list, because the tenant decides how many there are, and one process serves all shoots of a seed. That is enough to find a foreign installation, but not to count its objects.

NFD alone counts as a conflict: the driver images are only found with our own NFD rule. If a second installation appears after ours, we report it and never remove ours. A tenant who wants to keep their own operator needs a Shoot that doesn't name this extension.

A short race remains between the check and the first write. The design accepts it *(author's call)*.

## What gets installed

One ManagedResource holds the 19 objects from NVIDIA's chart, its 8 CRDs (5 from the chart, 3 from NFD) and the namespace `gpu-operator`.

- **Chart:** the original archive is embedded, and a test verifies its checksum. An update replaces one file.
- **CRDs:** Gardener's chart renderer skips them, so we read them from the archive. From the first release on, they carry `resources.gardener.cloud/keep-object: "true"`. It has to be on the live object before the ManagedResource is deleted.
- **Namespace:** labelled `privileged` for `enforce`, `audit` and `warn` of the pod security admission. It is deleted with the operator, including anything a tenant put there.

The values are those in the handover, with these changes:

| Value | Setting | Reason |
|---|---|---|
| `driver.imagePullPolicy` | `IfNotPresent` instead of `Always` *(author's call)* | A driver pod can start after a VM restart even if the registry doesn't answer. |
| Tolerations of the DaemonSets and the NFD worker | Tolerate every taint *(author's call)* | A GPU pool with an extra taint would otherwise get no driver, while the operator reports ready. |
| `daemonsets.annotations` | `cluster-autoscaler.kubernetes.io/enable-ds-eviction: "false"` *(author's call)* | When the autoscaler empties a node, the driver should stay until the GPU workloads have ended. |
| Scheduling of the operator, NFD master and NFD garbage collector | Nodes that allow system components, with tolerations taken from the Shoot *(author's call)* | In a shoot where every pool is tainted, they would otherwise never start. |

`toolkit.installDir: /opt/nvidia` stays. Garden Linux mounts `/usr` read-only, so the chart's default can't work there *(inferred)*.

## Webhook

It adds `--extra-target-namespace=gpu-operator` to the shoot's `gardener-resource-manager` Deployment, through `EnsureGardenerResourceManagerDeployment`.

- **Scope:** only namespaces with the label `extensions.gardener.cloud/gpu-nvidia: "true"`, and only objects with `app=gardener-resource-manager`. gardenlet sets the namespace label before it deploys the resource manager.
- **Argument:** append it if this exact string is missing. The library helpers `EnsureStringWithPrefix` and `EnsureStringWithPrefixContains` must not be used, because they break arguments that other extensions added.
- **No GPU check:** the argument is added whenever the extension is enabled. Otherwise, every first or last GPU pool would restart the resource manager.

Keep the webhook separate from the rest. Upstream is discussing a setting that would replace it ([gardener#14427](https://github.com/gardener/gardener/issues/14427)).

## Health

The operator's own status isn't enough. `ClusterPolicy` stays "not ready" after every chart update until all GPU nodes are replaced, because the chart version is part of the driver's pod template. And it reports "ready" when a GPU node was never recognised and has no driver.

### Node check, reported in `EveryNodeReady`

It looks at the nodes of supported GPU pools, found through the label `worker.gardener.cloud/pool`. A node works if its allocatable `nvidia.com/gpu` is at least the `gpu` count of its own machine type in the CloudProfile. Comparing it with the node's capacity isn't enough: the capacity only counts the GPUs that the device plugin found when it started.

- **Skipped:** nodes that are being deleted, nodes whose own machine type has no GPU, which happens while a pool changes its machine type, and failed nodes that Gardener preserves on purpose.
- **Deadline:** 15 minutes per node, counted from the moment the check first sees the node `Ready` but without all its GPUs. This covers new nodes and working nodes that lose a GPU. One failed GPU out of four counts as broken. The landscape can change the value in the chart. It is a guess until it has been measured on a real node.
- **Before the deadline:** `Progressing`. **After it:** `False`, with the node, the pool and the likely reason. The reason comes from the driver pod, for example an image that can't be pulled. It only affects the text.
- **While any node of the shoot isn't `Ready`,** the check reports `True` *(author's call)*, and the deadlines keep running. gardenlet stops at the first extension condition that isn't `True`, so our message would otherwise hide Gardener's own. Preserved failed nodes don't count here, because gardenlet reports other problems before those, too.

Three properties of this check to know when building it:

- **The start times are kept in memory.** After a restart of the extension, the 15 minutes begin again *(author's call)*.
- **Every `Progressing` result needs a threshold that never expires in practice.** Gardener's health check library has one timer per condition and not per node. Without a threshold it turns `Progressing` into `False` at once. With 15 minutes, it would do so while nodes join one after another.
- **Once the condition is `False`, it stays so until the check reports `True`,** even if the only node left is a new one that is still loading. This comes from the library, and the design accepts it *(author's call)*.

### Installation check, reported in `SystemComponentsHealthy`

All rows are evaluated, the messages are joined, and the worst status wins:

| Situation | Status |
|---|---|
| Foreign installation found, before or after ours | `False` at once, naming the objects. If ours doesn't exist, the other rows are skipped. If no GPU pool is supported either, the message doesn't ask to remove the objects, because nothing would be installed then. |
| A GPU pool with another OS or architecture | `False` at once, naming the pool. If Garden Linux GPU pools exist too, the message warns about the mix. |
| A GPU pool with an unlisted OS version | `False` at once, naming the version and the supported ones |
| ManagedResource missing although it is needed | `Progressing`, `False` after 15 minutes |
| `ClusterPolicy` missing, without a state, or with reason `ReconcileFailed`, while our ManagedResource exists. Skipped if no pool is supported or unknown, because the operator is then being removed. | `Progressing`, `False` after 15 minutes |
| None of these | `True` |

- **The OS version comes from the worker pool in the Shoot,** so a pool with zero nodes is reported too. The one exception is a node of that version that already offers its GPUs: then nothing is reported. Its version is read from `status.nodeInfo.osImage` *(inferred, to be proven on a real node)*.
- **The check counts the 15 minutes itself,** like the node check, and keeps the start in memory. The library's timer starts again after every error, for example when the shoot's API server doesn't answer once. The time starts again for a new installation and after hibernation.
- **`OperandNotReady` isn't reported,** because it is normal after every chart update. The node check covers what matters.
- **After ours is installed,** only a second `ClusterPolicy` or a `GPUCluster` that isn't ours counts as foreign.
- **With a foreign installation and none of ours,** the node check reports `True` *(author's call)*, because those nodes aren't ours to judge.
- **`CheckManagedResource` isn't registered,** because gardenlet already checks every ManagedResource of a shoot. But it stops at the first extension condition that isn't `True`, so our message would hide a failed apply. So whenever a row applies while our ManagedResource exists and its condition `ResourcesApplied` reports a failure, the check adds that error to its message. The status stays as in the table. If the failed apply is the only problem, the check reports `True` and leaves it to gardenlet.
- **The heartbeat controller is required.** Without a heartbeat for 5 minutes, gardenlet sets the conditions of these shoots to `Unknown`.

### Not covered

- a container runtime that breaks later while the node still offers its GPUs
- a failing metrics exporter, feature discovery or validator, as long as the node offers its GPUs
- nodes of pools whose machine type is missing from the CloudProfile
- other failures in `EveryNodeReady`, such as missing nodes, for up to 15 minutes while a GPU node loads

## Deployment on the seed

- Two replicas with leader election by default *(author's call)*, because the webhook refuses changes while it is down.
- Restricted pod security, read-only root filesystem, and only the RBAC rights the parts above need.
- No internet access: the pod doesn't get the label that allows traffic to public networks.
- The landscape can set replicas, resources, log level and the health deadline. NVIDIA's versions can't be changed there.

## Build and release

- **Image:** a static binary on `gcr.io/distroless/static-debian13:nonroot`, pinned by digest, for amd64 and arm64. `scratch` would save almost nothing and lacks `/tmp`.
- **CVE gate:** `grype` fails the build on any finding, of any severity. Exceptions are only allowed for findings that don't affect our image. They need a reason and an expiry date in the repo, and the release notes list them *(author's call)*. `govulncheck` runs on the source. Gardener v1.156.1 brings two outdated dependencies (`golang.org/x/net`, `otlptrace`), which our `go.mod` raises.
- **Pull requests:** lint, unit tests, integration tests, image build and scan without pushing, chart checks.
- **Release on a `v*` tag, in this order:** tests, build, scan, write the image's digest into the chart, push the image, push the chart, sign both, verify the signatures, create the GitHub Release. Nothing is pushed if tests, build or scan fail, and there is no GitHub Release unless the signatures verify. A failed run can leave an image or chart in the registry without a release.
- **Signatures:** cosign with the GitHub workflow's identity, plus provenance and SBOM attestations.
- **Release assets:** an `operator.gardener.cloud/v1alpha1` `Extension` that refers to the chart by tag and digest, and the commands to verify the signatures.
- **Daily scan** of the latest release and of `main`. It opens an issue on a finding, because an image that is clean today won't stay clean.

| Artifact | Location |
|---|---|
| Image | `ghcr.io/opendefensecloud/gardener-extension-gpu-nvidia` |
| Chart | `ghcr.io/opendefensecloud/charts/gardener-extension-gpu-nvidia` |

The first release is v0.1.0. Its notes say whether it has run on a real GPU node.

**Only a person can do this:** set both packages to public after the first release, and protect `main` and the `v*` tags.

## Tests

Code is written test-first. Only the last level needs a GPU.

| Level | Covers | Where |
|---|---|---|
| Unit | Pool detection, rendering (exactly 8 CRDs, annotations, no hook objects, pinned versions, all supported Kubernetes versions), every step of Reconcile and the other operations, the webhook with another extension's argument present, every row and rule of the health checks | every pull request |
| Integration, with a local API server and Gardener's resource manager code | The real chart is accepted, CRDs stay when the operator goes, foreign objects are recognised, removal works without the namespace argument | every pull request |
| kind, shipped image | Extension, resource manager and the real GPU Operator together, on a node labelled as if it had a GPU: the webhook adds its argument, all objects are applied, the operator requests the right driver image, and the health checks report the missing driver | every pull request, on GitHub's runners. Must pass before a release. |
| kind, mock GPU | Our chart values with driver and toolkit switched off, and NVIDIA's mock GPU, up to `nvidia.com/gpu` on the node | the same runners. Tried early; it doesn't block v0.1.0 if it proves unstable *(author's call)*. |
| Real shoot with a G2 node | The list in the handover, section "To prove on a real GPU node", plus the points below | by hand, after the first release |

The overrides for the mock GPU exist only in test code, never as a setting in the shipped image. The faked node uses a kernel version that doesn't exist, so that no real driver image is loaded on the runner.

Additions to the handover's list:

- time from `Ready` to `nvidia.com/gpu`, to set the deadline
- the format of `osImage`
- deleting a shoot while `ClusterPolicy` isn't ready
- removing the extension from a shoot that keeps its GPU pool
- restarting a driver pod while GPU workloads run
- scaling down a node while a GPU pod runs on it
- cordoning a GPU node and restarting its driver pod

## What operators must know

These points belong in the README.

Security and licence:

- **CVE-free covers only our own image.** The NVIDIA images it installs have known findings. In a scan on 2026-12-30, the GPU Operator, container toolkit, device plugin and metrics exporter images had 40 to 53 findings of high severity each.
- **The driver images are unsigned and can't be pinned by digest** in this mode. They run privileged. CI records their digests and reports a change.
- **NVIDIA doesn't list Garden Linux as supported,** and calls ready-made drivers a preview feature.
- **The driver has NVIDIA's own licence.** This repo only refers to the images. Whoever offers GPU nodes to others has to check the terms.

When it applies:

- **A GPU pool gets no driver and no warning** if the Shoot doesn't name the extension.
- **Every machine type with `gpu` above 0 is treated as NVIDIA.** GPUs attached separately on GCP aren't detected.
- **All GPU pools of a shoot need Garden Linux on amd64.** The operator reads the OS from one node and uses it for all.
- **An existing GPU Operator, NFD, their leftover CRDs, a namespace called `gpu-operator` or a RuntimeClass called `nvidia`, `nvidia-cdi` or `nvidia-legacy`** block the installation until they are removed. Whoever wants to keep their own operator needs a Shoot that doesn't name this extension.
- **An OS image must not be offered before its driver exists** and a release of this extension lists it. Otherwise, an OS update takes the GPUs away from running workloads.

In operation:

- **The namespace `gpu-operator` belongs to the extension.** It is deleted with the operator, including anything a tenant put there. The 8 CRDs stay on purpose, and NFD labels may stay on nodes.
- **A chart update restarts the toolkit and the device plugin** on all GPU nodes at the shoot's next reconcile. The driver itself stays until a node is replaced, so a driver fix needs new nodes.
- **Deleting a driver pod by hand** evicts the GPU workloads on that node.
- **A starting driver pod lifts a cordon** from its node, whoever set it. Use a taint to keep pods away.
- **The Shoot's status doesn't show** everything. See "Not covered" above.

## Left to the builder

Package layout, names of internal types, wording of messages, linter settings, the scripts that update chart and OS list, and which parts of the [provider-hcloud](https://github.com/opendefensecloud/gardener-extension-provider-hcloud) template to reuse for Makefile and CI.
