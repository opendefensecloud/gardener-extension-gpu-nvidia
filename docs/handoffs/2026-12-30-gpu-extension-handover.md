# Handover: Gardener extension for NVIDIA GPUs (2026-12-30)

Start here to design and build this repo. Until now it holds only a licence.

This repo is **public**. Landscape names, project IDs, tenant names and internal URLs stay in the private landscape repo, which has its own GPU handoff.

**Nothing here has run on a GPU node yet.** The findings come from reading source code, vendor docs and registries, and from rendering NVIDIA's chart offline. Points marked *(inferred)* follow from code but were not observed.

## Goal

When a shoot has a worker pool with NVIDIA GPUs, the platform installs what pods need to use them: driver, container toolkit, device plugin and metrics exporter. The user of the shoot installs nothing.

Done means: in a new shoot with one GPU node, a pod that requests `nvidia.com/gpu: 1` runs `nvidia-smi`, and a broken driver shows up in the Shoot's status.

## Settled

| Topic | Decision | Reason |
|---|---|---|
| What gets installed | NVIDIA GPU Operator, chart v26.7.3 | Gardener's own guide and its AI conformance run use it |
| How | Our own small extension, resource kind `Extension` | No released extension exists. Gardener gives us repair, status, hibernation and clean deletion |
| Node OS | Garden Linux with its ready-made driver images | NVIDIA has no ready-made driver for Ubuntu's GCP kernel, so every Ubuntu node would compile it |
| Driver branch | 580 | Long-term support until June 2028. 595 ends in March 2027. The installer has no 620 |
| Interface to pods | Device plugin (`ClusterPolicy`) | The operator's DRA mode is experimental and can't be migrated to in place |
| Driver updates | `autoUpgrade: false` | Only Gardener replaces nodes. The default can leave nodes cordoned |

First target: NVIDIA L4 on GCP G2 machines (1, 2 or 4 GPUs per node).

Versions to build against: Gardener v1.156.1 (its `go.mod` needs Go 1.27.3), Kubernetes 1.35 to 1.37, Garden Linux 2150.x, containerd 2.3. The `gardener/gardener` version in our `go.mod` must not be newer than the landscape's gardenlet.

## What the extension does

1. **Finds out whether the shoot has a GPU pool.** The `Cluster` resource holds both the Shoot and its CloudProfile, and `machineTypes[].gpu` gives the GPU count. That field doesn't name the vendor (open decision 6).
2. **Renders the pinned chart** with our values into one ManagedResource, together with the CRDs and the `gpu-operator` namespace (labelled `pod-security.kubernetes.io/enforce: privileged`).
3. **Runs a webhook** that lets the shoot's gardener-resource-manager (GRM) manage the `gpu-operator` namespace.
4. **Reports health** for the ManagedResource and for `ClusterPolicy` `status.state`.
5. **Cleans up** when the shoot is deleted or no longer has a GPU pool, and does nothing while the shoot is hibernated. Losing the last GPU pool has to be handled in `Reconcile`: Gardener deletes the `Extension` resource only when the Shoot or the registration no longer asks for it.

`Reconcile` returns once the ManagedResource is written. It doesn't wait for a GPU node: the driver takes minutes, and a pool can have zero nodes.

## Traps

**GRM ignores unknown namespaces.** In v1.156.1 it watches only `kube-system`, `kubernetes-dashboard` and `kube-node-lease`. Anything else fails with `unknown namespace for the cache`. The supported way: implement `EnsureGardenerResourceManagerDeployment` (`extensions/pkg/webhook/controlplane/genericmutator`) and add the argument `--extra-target-namespace=gpu-operator`. Add it only if missing, and keep arguments from other extensions. The older workaround, changing GRM's ConfigMap, is reported as fragile in [gardener#14427](https://github.com/gardener/gardener/issues/14427).

**The webhook can block more than GRM.** Its failure policy defaults to `Fail`, so while the extension is down, every matching change is refused. Two selectors keep it narrow:

- *Namespace:* `BuildExtensionTypeNamespaceSelector` picks the label `extensions.gardener.cloud/<type>: "true"`, which gardenlet sets on the control plane namespace of each shoot that uses the extension.
- *Object:* `app=gardener-resource-manager`. Without it, the webhook catches every Deployment in that namespace, including the kube-apiserver.

Build it with `extensionswebhook.New`, `genericmutator.NewMutator`, type `appsv1.Deployment` and `TargetSeed`. The usual `controlplane.New` doesn't fit, because it selects shoots by cloud provider.

**`kube-system` is no way around this.** It has a deny-all NetworkPolicy, and the operator's Role would get full access to all Secrets there.

**Gardener's chart renderer drops Helm hooks and skips `crds/`.** Add the 8 CRDs yourself: 5 from the chart, 3 from its Node Feature Discovery (NFD) subchart. The dropped hooks upgrade CRDs and clean up on uninstall.

**ManagedResource health misses a broken driver.** It sees the operator's Deployment, but not the DaemonSets the operator creates. That's why the `ClusterPolicy` check is needed. With no GPU node, the operator reports ready, so a pool at zero raises no false alarm.

**`ClusterPolicy` is also not ready when nothing is broken** *(inferred)*. It happens in two cases:

- *A new GPU node* is still loading its driver.
- *A new release of this extension* changes the driver's DaemonSet, for example its repository path. The DaemonSet updates only when its pods are deleted (`OnDelete`), and the operator wants every pod on the newest version. With `autoUpgrade: false` that lasts until all GPU nodes are replaced.

Open decision 4 has to cover both.

**Shoot deletion** *(inferred)*. Gardener's cleaner deletes objects without the label `shoot.gardener.cloud/no-cleanup`, and the running operator creates its own again. Three groups of objects:

- *From our ManagedResource:* labelled automatically if it is created with `managedresources.NewForShoot` or `CreateForShoot`.
- *DaemonSets and pods the operator creates:* labelled through `daemonsets.labels` in the values below.
- *Services the operator creates:* not labelled, and no chart value for it was found. Watch for delays in the deletion test.

**The driver image must match the node's kernel exactly.** The operator builds the image name `<repository>/driver:<version>-<kernel>-<os>`. The installer's release number is part of `<repository>`, so a new Garden Linux kernel usually needs a new installer release, and with it a **new release of this extension before the OS image is offered**. These images have come between under an hour and 26 days after the OS release. For 2150.17.0 it was 26 days.

**The extension must stay in the default order.** Gardener reconciles `Extension` resources before it touches the workers (`lifecycle.reconcile: AfterKubeAPIServer`), so a new driver version reaches the shoot before new nodes do. `AfterWorker` would reverse that. "Done" only means that the ManagedResource is written. To be sure, `Reconcile` can wait until it is *applied*. It must not wait until it is *healthy*, because a new shoot has no nodes at that point.

**The toolkit needs another path on Garden Linux.** The installer's values set `/opt/nvidia` instead of the chart's `/usr/local/nvidia`. They don't say why, so keep it.

**The installer's own values file uses driver 615.** We override it with 580.

## Values that render

These render with chart v26.7.3 for Kubernetes 1.36.8. With CRDs the result is about 361 KB, or 22 KB compressed, so size is no problem for a ManagedResource.

```yaml
psa:
  enabled: true
cdi:
  enabled: true
operator:
  upgradeCRD: false        # a Helm hook, which Gardener drops
  cleanupCRD: false
driver:
  usePrecompiled: true
  version: "580"
  repository: ghcr.io/gardenlinux/gardenlinux-nvidia-installer/1.31.0
  imagePullPolicy: Always  # as in the installer's values file
  upgradePolicy:
    autoUpgrade: false     # only Gardener replaces nodes
toolkit:
  installDir: /opt/nvidia  # as in the installer's values file
migManager:
  enabled: false           # the L4 can't be split with MIG
daemonsets:
  labels:
    shoot.gardener.cloud/no-cleanup: "true"
  tolerations:
    - {key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}
node-feature-discovery:
  worker:
    tolerations:
      - {key: nvidia.com/gpu, operator: Exists, effect: NoSchedule}
    config:
      sources:
        custom:            # from the installer: gives the driver image its suffix "gardenlinux0"
          - name: gardenlinux-version
            labelsTemplate: |
              {{ range .system.osrelease }}feature.node.kubernetes.io/system-os_release.VERSION_ID=0
              {{ end }}
            matchFeatures:
              - feature: system.osrelease
                matchExpressions:
                  GARDENLINUX_VERSION: {op: Exists}
```

Installer release 1.31.0 has driver images for Garden Linux 2150.0.0 to 2150.19.0, tagged `580-<kernel>-cloud-amd64-gardenlinux0`. The newest ones, checked on 2026-12-30:

| Garden Linux | Kernel |
|---|---|
| 2150.15.0 | 6.18.63 |
| 2150.17.0 | 6.18.65 |
| 2150.18.0 | 6.18.67 |
| 2150.19.0 | 6.18.70 |

## Decisions still open

Settle these in the design. Each has a proposal.

1. **How is it switched on?** Either the Shoot names the extension in `spec.extensions`, or the registration sets `autoEnable: [shoot]` and it covers every shoot. *Proposal:* do nothing when a shoot has no GPU pool. Then the same code fits both, and the landscape decides in its registration. Start without `autoEnable`, because it puts the webhook in front of every shoot's GRM.
2. **What happens when the last GPU pool goes?** Deleting the CRDs also deletes every object of those kinds, and the tenant may use NFD too. *Proposal:* remove the operator and keep the CRDs, with the annotation `resources.gardener.cloud/keep-object: "true"`. This runs before the GPU nodes are removed. NFD's labels probably stay on the other nodes, because the hook that removes them is dropped.
3. **What if the shoot already has a GPU Operator or NFD?** Two installations clash over the CRDs. *Proposal:* detect it, change nothing and report it in the Extension's status.
4. **When does `ClusterPolicy` make the Shoot unhealthy?** Gardener already counts the ManagedResource's health in the Shoot condition `SystemComponentsHealthy`. Open is only the extra check. *Proposal:* report "not ready" as `Progressing` for a limited time, then as unhealthy. For the time after a release, check whether each node's driver works instead of whether its pod is the newest.
5. **What if there is no driver image for a shoot's OS version?** An error from `Reconcile` stops the shoot's reconcile before new nodes come, but it also blocks every other change to that shoot. *Proposal:* report it in the Extension's status and leave prevention to the landscape repo's check.
6. **How are NVIDIA GPUs told apart from others?** *Proposal:* version 1 treats every machine type with `gpu` above 0 as NVIDIA and says so in the README. On nodes, the operator itself goes by NVIDIA's PCI vendor ID.
7. **What is the extension type called?** The registration, the namespace label and the webhook use the name, so it is hard to change later. *Proposal:* `gpu-nvidia`, as in the repo name.
8. **Can users configure anything?** *Proposal:* not in version 1. No `providerConfig`.
9. **Who reads the GPU metrics?** The exporter runs, but nothing collects from it. *Proposal:* leave it out of version 1.

## What belongs where

| Repo | Content |
|---|---|
| This one | Code, chart, tests, design, pinned operator and driver versions, list of supported OS versions |
| Landscape repo (private) | Registration of the extension with a pinned version, machine types (done), check that an OS image has a driver before it is offered |
| The controller that creates our shoots (private) | GPU pool details: label `gardener.cloud/accelerator`, taint `nvidia.com/gpu:NoSchedule`, minimum of 0 nodes |

The label matters for scaling *(inferred)*: without it, the autoscaler counts a GPU node as ready before its driver is, and may add nodes that aren't needed.

## Building and releasing

Use [gardener-extension-provider-hcloud](https://github.com/opendefensecloud/gardener-extension-provider-hcloud) v0.12.0 as template for Makefile, Dockerfile, linting and CI. It builds against Gardener v1.156.0. Read it on GitHub or pull first, since a local clone may be older.

Its release publishes images to `ghcr.io/opendefensecloud` and a `controller-registration.yaml`. Our landscape registers extensions as `operator.gardener.cloud/v1alpha1` `Extension` with an `ociRepository`, so this repo's release also has to:

- push the Helm chart to `ghcr.io` as an OCI artifact
- sign chart and image, so that anyone can check where they come from. *Proposal:* cosign with the GitHub workflow's identity, so there is no key to keep. The template has no signing

Keep the packages public. Gardener can use a pull secret for an extension's chart, but [not for its image](https://github.com/gardener/enhancements/issues/76).

The driver is under NVIDIA's own licence, not Apache-2.0. Reference the driver images, and keep driver files out of this repo and its images.

## First steps

1. **Design.** Work through the open decisions with the user and write the design doc. *Done when* each of the 9 points has an answer and the user has approved the doc.
2. **Skeleton.** Go module, one controller, chart, CI. *Done when* CI builds the image and runs the tests.
3. **ManagedResource.** Test-first. *Done when* tests show that a shoot with a GPU pool gets all chart objects, the 8 CRDs and the namespace, that one without gets nothing, and that a hibernated one is left alone.
4. **Webhook and health checks.** *Done when* tests cover an argument list that already has another extension's namespace, and a `ClusterPolicy` that isn't ready.
5. **First release.** *Done when* chart and image are on `ghcr.io` and their signatures verify.
6. **Test on a real shoot** with one G2 node. *Done when* everything in the next section has a result.

Any use of a kubeconfig needs the user's yes first, for each command and also for local clusters. A G2 node costs money, so ask before creating one.

## To prove on a real GPU node

- The driver loads on Garden Linux 2150.17.0 with an L4. How long from node `Ready` to `nvidia.com/gpu`?
- A pod that requests a GPU runs `nvidia-smi`.
- The toolkit writes `/etc/containerd/conf.d/99-nvidia.toml` and restarts containerd. Do Gardener's node agent and running pods cope?
- Replacing the node, scaling 0 → 1 → 2, hibernating and waking up, deleting the shoot.
- The Shoot's status stays right while a new node loads its driver, and after a release that changes the driver path.
- The driver comes back after a VM restart. Google stops GPU VMs for host maintenance.
- It works with Cilium. No public report of GCP, L4 and Cilium together was found.

NVIDIA doesn't list Garden Linux as supported, and the installer project's own cluster test has been switched off since 2026-11-19.

## Code to learn from

- [gardener-extension-shoot-agent-sandbox](https://github.com/gardener/gardener-extension-shoot-agent-sandbox): official, about 1,500 lines of Go, installs one operator into shoots. Best model for the structure. See `pkg/controller/lifecycle`, `pkg/controller/healthcheck`, `pkg/webhook`. Built against Gardener v1.139.1, so its webhook predates the hook above.
- [gardener-extension-ai-acceleration](https://github.com/shreyas-s-rao/gardener-extension-ai-acceleration): one developer's prototype that installs the GPU Operator. See `pkg/component/nvidia/gpuoperator` and `charts/internal/nvidia/gpu-operator/values-custom.yaml`. It has no releases, uses Gardener v1.136.1 and chart v25.10.1, and carries much we don't need. A reference, not a dependency. Apache-2.0, so copied code keeps its notice.

An official extension may come later: [gardener/org#126](https://github.com/gardener/org/issues/126) asked for one and was closed on 2026-10-29, because new extensions first need an enhancement proposal.

## Sources

- [Gardener: GPU guide](https://gardener.cloud/docs/guides/administer-shoots/gpu/)
- [Garden Linux NVIDIA installer](https://github.com/gardenlinux/gardenlinux-nvidia-installer), values in `helm/gpu-operator-values.yaml`
- [NVIDIA GPU Operator: supported platforms](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/platform-support.html)
- [NVIDIA: driver branches and end dates](https://docs.nvidia.com/datacenter/tesla/drivers/latest/supported-drivers-and-cuda-toolkit-versions.html)
- [Gardener: ManagedResources](https://github.com/gardener/gardener/blob/v1.156.1/docs/concepts/resource-manager.md)
- [Gardener: health check library](https://github.com/gardener/gardener/blob/v1.156.1/docs/extensions/healthcheck-library.md)
- [Gardener: registering extensions](https://github.com/gardener/gardener/blob/v1.156.1/docs/extensions/registration.md)
- [Gardener AI conformance run](https://github.com/gardener/gardener-ai-conformance)
