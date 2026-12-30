# GPU Extension Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build and release `gardener-extension-gpu-nvidia` v0.1.0, a Gardener extension that installs the NVIDIA GPU Operator into shoots with GPU worker pools and reports broken GPU nodes in the Shoot's status.

**Architecture:** One controller binary with a lifecycle actuator for `Extension` resources of type `gpu-nvidia`, a webhook on the shoot's `gardener-resource-manager` (GRM) Deployment, and two health checks. The actuator renders NVIDIA's embedded chart into one ManagedResource. Pure packages (pool detection, OS versions, rendering, foreign installation check) carry the logic and are shared by actuator and health checks.

**Tech Stack:** Go 1.27.5, gardener/gardener v1.156.1 extension library, controller-runtime v0.25.3, k8s.io v0.37.4, Ginkgo/Gomega, envtest, kind, Helm 4, GitHub Actions, grype, cosign.

**Spec:** [2026-12-30-gpu-extension-design.md](../specs/2026-12-30-gpu-extension-design.md). Read it together with the task; the spec wins if they differ.

## Global Constraints

- Module path `github.com/opendefensecloud/gardener-extension-gpu-nvidia`, `go 1.27.5`.
- `go.mod` requires `github.com/gardener/gardener v1.156.1` **and** `github.com/gardener/gardener/pkg/apis v1.156.1`.
- `go.mod` raises indirect dependencies with known CVEs: `golang.org/x/net` ≥ v0.64.0, `go.opentelemetry.io/otel/exporters/otlp/otlptrace*` ≥ v1.48.0, `github.com/labstack/echo/v4` ≥ v4.16.3.
- Extension type `gpu-nvidia`; image `ghcr.io/opendefensecloud/gardener-extension-gpu-nvidia`; chart `ghcr.io/opendefensecloud/charts/gardener-extension-gpu-nvidia`.
- Chart GPU Operator v26.7.3, installer 1.31.0, driver branch `580`, `toolkit.installDir: /opt/nvidia`.
- Oldest gardenlet v1.147.0. Shoot Kubernetes 1.35 to 1.37.
- Every Go file starts with `// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project` and `// SPDX-License-Identifier: Apache-2.0`. Copied files keep the original header and say what was changed.
- The repo is public. No names of companies, customers, tenants, landscapes or internal URLs in code, docs, commits, PRs or release notes.
- **Never use a kubeconfig, and never start envtest or kind on a developer machine.** Tests that need an API server run only in GitHub Actions. Locally: unit tests, `go vet`, `helm lint` and `helm template`.
- GitHub Actions are pinned by commit SHA with the version as a comment. Workflows start with `permissions: {}` or `contents: read`.
- Test-first: write the test, see it fail, implement, see it pass.

## Review Focus

1. **A worker pool with missing optional fields** (`machine.architecture` or `machine.image` is nil, or the `Cluster` has no CloudProfile): nil architecture means amd64, a nil image means unsupported, a missing CloudProfile is an error. Never a panic. → Task 2
2. **The shoot has no NVIDIA or NFD CRDs at all**, so listing a `ClusterPolicy` fails with "no match": that is the normal first install, not an error and not a conflict. → Task 4
3. **The shoot's API server doesn't answer during a health check:** the check returns an error, so the condition becomes `Unknown` and not `False`, and running deadlines aren't lost. → Tasks 7 and 8
4. **An unusual gardenlet version** (`v1.157.0-dev-abc123`, or empty in `helm lint`): the chart's version gate accepts both and rejects `v1.146.9`. → Task 9
5. **An empty `providerConfig`** (`{}` or `null`), as some tools write by default: treated as not set. → Task 6

## File Structure

| Path | Responsibility |
|---|---|
| `cmd/gardener-extension-gpu-nvidia/main.go`, `app/{app,options}.go` | Process start, flags, manager, wiring |
| `pkg/constants/constants.go` | The names below, nothing else |
| `pkg/gpupool/` | Which worker pools have GPUs and are supported |
| `pkg/osversions/` | Embedded `versions.yaml`: installer, driver, Garden Linux versions |
| `pkg/gpuoperator/` | Embedded chart archive, values, rendering |
| `pkg/foreign/` | Finds installations that aren't ours |
| `pkg/webhook/` | GRM ensurer and webhook registration |
| `pkg/controller/lifecycle/` | Actuator and controller registration |
| `pkg/controller/healthcheck/` | Node check, installation check, registration |
| `charts/gardener-extension-gpu-nvidia/` | Deployment on the seed |
| `example/extension.yaml` | `operator.gardener.cloud/v1alpha1` registration |
| `hack/osversions/main.go` | Generates and checks `versions.yaml` |
| `test/integration/` | envtest suite, build tag `integration` |
| `test/e2e/` | kind tests |
| `.github/workflows/{ci,release,scan}.yaml` | CI, release, daily scan |

Names in `pkg/constants`:

```go
const (
	ExtensionType           = "gpu-nvidia"
	ExtensionName           = "gardener-extension-gpu-nvidia"
	ManagedResourceName     = "extension-gpu-nvidia"
	OperatorNamespace       = "gpu-operator"
	TargetNamespaceArgument = "--extra-target-namespace=gpu-operator"
	GPUResource             = corev1.ResourceName("nvidia.com/gpu")
)
```

---

### Task 1: Skeleton, image and CI

**Files:**
- Create: `go.mod`, `go.sum`, `VERSION` (`v0.1.0-dev`), `Makefile`, `Dockerfile`, `.dockerignore`, `.gitignore`, `.golangci.yaml`, `.grype.yaml`, `pkg/constants/constants.go`, `cmd/gardener-extension-gpu-nvidia/main.go`, `cmd/gardener-extension-gpu-nvidia/app/{app,options}.go`, `.github/workflows/ci.yaml`
- Test: `cmd/gardener-extension-gpu-nvidia/app/app_test.go`

**Interfaces:**
- Produces: `app.NewCommand() *cobra.Command`, the constants above, and the make targets `build`, `test`, `lint`, `vuln`, `image`.

- [ ] **Step 1: Write the failing test**

```go
It("prints its version and exits without a cluster", func() {
	cmd := app.NewCommand()
	Expect(cmd.Use).To(Equal("gardener-extension-gpu-nvidia"))
	Expect(cmd.Flags().Lookup("leader-election-id").DefValue).To(Equal("gardener-extension-gpu-nvidia-leader-election"))
	Expect(cmd.Flags().Lookup("version")).NotTo(BeNil())
})
```

- [ ] **Step 2:** `go test ./cmd/...` fails because the package doesn't exist.
- [ ] **Step 3:** Implement `app` after registry-cache's `cmd/.../app` (general, REST, manager, controller, heartbeat, reconciler and switch options; no config file, no webhooks yet). Add both ready checks (`informer-sync`, `webhook-server`) and the `ping` health check. Disable the client cache for `Secret` and `Deployment`. Only the heartbeat controller is registered for now.
- [ ] **Step 4:** `go test ./...` passes; `go run ./cmd/gardener-extension-gpu-nvidia --version` prints a version.
- [ ] **Step 5: Dockerfile.** Two stages: `golang:1.27.5` by digest, `CGO_ENABLED=0`, `-trimpath`, ldflags `-w` with the version from build arg `EFFECTIVE_VERSION`; then `gcr.io/distroless/static-debian13:nonroot` by digest with only the binary and the label `org.opencontainers.image.source`.
- [ ] **Step 6: `ci.yaml`** on `pull_request` and pushes to `main`: job `test` (golangci-lint v2.16.0, `go mod tidy` leaves no diff, unit tests with `-race`, govulncheck v1.11.0) and job `image` (buildx for linux/amd64 and linux/arm64 without pushing, grype on both with `only-fixed: false` and `severity-cutoff: negligible`, `docker run <image> --version`).
- [ ] **Step 7:** Commit `feat: add extension skeleton, image and CI`, push, open a draft PR, and see both jobs green.

### Task 2: GPU pools and OS versions

**Files:**
- Create: `pkg/gpupool/gpupool.go`, `pkg/osversions/osversions.go`, `pkg/osversions/versions.yaml`, `hack/osversions/main.go`
- Modify: `.github/workflows/ci.yaml` (job `os-versions`: `go run ./hack/osversions --check`)
- Test: `pkg/gpupool/gpupool_test.go`, `pkg/osversions/osversions_test.go`, `hack/osversions/main_test.go`

**Interfaces:**
- Produces:

```go
package osversions
func Installer() string                      // "1.31.0"
func Driver() string                         // "580"
func Supported() []string                    // newest first
func Listed(version string) bool

package gpupool
type Pool struct {
	Name, MachineType, Image, ImageVersion, Architecture string
	GPUs                                                 int64
}
type Result struct {
	Supported, Unsupported []Pool   // by OS name and architecture only
	Unknown                []string // pool names whose machine type isn't in the CloudProfile
}
func Detect(cluster *extensionscontroller.Cluster) (Result, error)
func MachineTypeGPUs(cluster *extensionscontroller.Cluster, machineType string) (count int64, known bool)
```

- [ ] **Step 1: Write the failing tests** for `Detect` as a table:

| Case | Expected |
|---|---|
| `gpu: "0"` | all lists empty |
| `gpu: "4"`, `gardenlinux`, amd64 | `Supported`, `GPUs` 4 |
| `gpu: "1"`, `gardenlinux`, version not listed | `Supported` |
| `gpu: "1"`, `ubuntu` / `gardenlinux-fips` / arm64 | `Unsupported` |
| `machine.architecture` nil | treated as `amd64` |
| `machine.image` nil | `Unsupported` |
| machine type missing from the CloudProfile | `Unknown` |
| pool with `minimum: 0` | counted like any other |
| no workers | all lists empty, no error |
| `Shoot` or `CloudProfile` nil | error |

For `osversions`: `Installer()` is `1.31.0`, `Driver()` is `580`, `Listed("2150.17.0")` is true, `Listed("2150.99.0")` is false, `Supported()[0]` is `2150.19.0` (compared as numbers, so `2150.10.0` comes before `2150.9.0`), and every entry has a kernel and a `sha256:` digest.

- [ ] **Step 2:** `go test ./pkg/...` fails to compile.
- [ ] **Step 3:** Implement both packages. `versions.yaml` has the keys `installer`, `driver` and `versions` (a list of `os`, `kernel`, `digest`).
- [ ] **Step 4: Generator.** Test first, with `httptest` servers for both sources: it finds the kernel in `https://packages.gardenlinux.io/gardenlinux/dists/<os>/main/binary-amd64/Packages.gz` (package `linux-image-cloud-amd64`), asks `ghcr.io/v2/gardenlinux/gardenlinux-nvidia-installer/<installer>/driver/manifests/580-<kernel>-cloud-amd64-gardenlinux0` for the digest, and leaves out versions without an image. `--check` exits 1 if an entry has no image or another digest, and names it. OS versions to try come from the installer's `versions.yaml` at the pinned tag, only `2150.*`.
- [ ] **Step 5:** Run the generator and commit its output; it holds 2150.0.0 to 2150.19.0, with kernels 6.18.63, 6.18.65, 6.18.67 and 6.18.70 for .15, .17, .18 and .19.
- [ ] **Step 6:** `go test ./...` passes and `go run ./hack/osversions --check` exits 0. Commit `feat: detect GPU pools and list supported OS versions`.

### Task 3: Rendering the operator

**Files:**
- Create: `pkg/gpuoperator/render.go`, `pkg/gpuoperator/values.go`, `pkg/gpuoperator/gpu-operator-v26.7.3.tgz`
- Test: `pkg/gpuoperator/render_test.go`, `pkg/gpuoperator/testdata/golden.yaml`

**Interfaces:**
- Consumes: `osversions.Installer()`, `osversions.Driver()`.
- Produces:

```go
type Config struct {
	KubernetesVersion string              // of the shoot
	SystemTolerations []corev1.Toleration // for operator, NFD master and garbage collector
	ExtraValues       map[string]any      // merged last; only tests set it
}
func Objects(cfg Config) ([]*unstructured.Unstructured, error)
func SecretData(cfg Config) (map[string][]byte, error) // brotli-compressed, for a ManagedResource
func CRDNames() []string                               // the 8 names, sorted
```

- [ ] **Step 1: Write the failing tests:**
  - the archive's SHA-256 equals a constant in the test
  - for 1.35.0, 1.36.8 and 1.37.1: 28 objects (19 from the chart, 8 CRDs, 1 namespace), identical across runs, and equal to the golden file (`-update` rewrites it)
  - `CRDNames()` equals the 8 names written out in the test
  - every CRD has `resources.gardener.cloud/keep-object: "true"`, and no other object has it
  - no object has a `helm.sh/hook` annotation
  - the namespace `gpu-operator` has `privileged` for `enforce`, `audit` and `warn`
  - the `ClusterPolicy` has `driver.usePrecompiled: true`, `driver.version: "580"`, repository `ghcr.io/gardenlinux/gardenlinux-nvidia-installer/1.31.0`, `driver.imagePullPolicy: IfNotPresent`, `driver.upgradePolicy.autoUpgrade: false`, `toolkit.installDir: /opt/nvidia`, `migManager.enabled: false`, `daemonsets.labels` with `shoot.gardener.cloud/no-cleanup: "true"`, and `daemonsets.annotations` with `cluster-autoscaler.kubernetes.io/enable-ds-eviction: "false"`
  - the DaemonSets' tolerations and the NFD worker's are `{operator: Exists, effect: NoSchedule}` and `{operator: Exists, effect: NoExecute}`
  - the operator, NFD master and garbage collector Deployments have the node selector `worker.gardener.cloud/system-components: "true"` and exactly `SystemTolerations`
  - the NFD worker configuration contains `system-os_release.VERSION_ID=0`
  - `SecretData` has one key, which ends in `.br`, and is below 100 KB
- [ ] **Step 2:** `go test ./pkg/gpuoperator/...` fails to compile.
- [ ] **Step 3:** Implement with `util.NewChartRendererForShoot(...).RenderArchive`, the CRDs from Helm's loader (`CRDObjects()`), and `managedresources.NewRegistry(...).AddSerialized` plus `SerializedObjects`. Release name and namespace are `gpu-operator`. The values come from the handover plus the changes in the spec.
- [ ] **Step 4:** Tests pass. Commit `feat: render the GPU Operator`.

### Task 4: Foreign installations

**Files:**
- Create: `pkg/foreign/foreign.go`
- Test: `pkg/foreign/foreign_test.go`

**Interfaces:**
- Consumes: `gpuoperator.CRDNames()`, `constants`.
- Produces:

```go
// Find returns readable names of objects that belong to another installation, sorted.
// controlPlaneNamespace identifies our ManagedResource. With installed=true, only a
// ClusterPolicy or GPUCluster that isn't ours counts.
func Find(ctx context.Context, shoot client.Client, controlPlaneNamespace string, installed bool) ([]string, error)
```

- [ ] **Step 1: Write the failing tests** with a fake client:

| Shoot contains | installed | Expected |
|---|---|---|
| nothing, `ClusterPolicy` kind unknown (NoMatch) | false | empty, no error |
| our 8 CRDs, origin `shoot--a--b/extension-gpu-nvidia` | false | empty |
| our CRDs, origin with another cluster ID in front | false | empty |
| a CRD without origin annotation | false | names the CRD |
| a CRD with the origin of another ManagedResource | false | names the CRD |
| Deployment in any namespace with `app.kubernetes.io/component=gpu-operator` | false | names it |
| Deployment with `app.kubernetes.io/name=node-feature-discovery` | false | names it |
| namespace `gpu-operator` without our origin | false | names it |
| our `ClusterPolicy` and a second one | true | names only the second |
| a `GPUCluster` that isn't ours | true | names it |
| foreign NFD Deployment | true | empty |
| the API returns a server error | either | error |

- [ ] **Step 2:** The tests fail to compile.
- [ ] **Step 3:** Implement with `metav1.PartialObjectMetadata` and `SplitOrigin` from `pkg/api/resources/v1alpha1/helper`. An origin that can't be parsed counts as foreign.
- [ ] **Step 4:** Tests pass. Commit `feat: detect foreign GPU Operator installations`.

### Task 5: Webhook

**Files:**
- Create: `pkg/webhook/ensurer.go`, `pkg/webhook/webhook.go`
- Test: `pkg/webhook/ensurer_test.go`, `pkg/webhook/webhook_test.go`

**Interfaces:**
- Consumes: `constants.TargetNamespaceArgument`, `constants.ExtensionType`.
- Produces: `webhook.Name = "resource-manager"`, `webhook.New(mgr manager.Manager) (*extensionswebhook.Webhook, error)`, `webhook.HasArgument(deployment *appsv1.Deployment) bool`.

- [ ] **Step 1: Write the failing tests:**
  - args `["--config=x"]` become `["--config=x", "--extra-target-namespace=gpu-operator"]`
  - with `--extra-target-namespace=agent-sandbox-system` present, both stay as separate arguments, in this order
  - calling it twice adds the argument once
  - an existing `--extra-target-namespace=gpu-operator-2` doesn't count as ours
  - a Deployment without a container called `gardener-resource-manager` is an error
  - the webhook has target seed, the namespace selector `extensions.gardener.cloud/gpu-nvidia` in `["true"]`, the object selector `app: gardener-resource-manager`, and only the type `apps/v1` Deployment
- [ ] **Step 2:** The tests fail to compile.
- [ ] **Step 3:** Implement an ensurer that embeds `genericmutator.NoopEnsurer` and overrides only `EnsureGardenerResourceManagerDeployment`. Use `slices.Contains` and `append`, not the library's string helpers.
- [ ] **Step 4:** Tests pass. Commit `feat: let the resource manager manage the gpu-operator namespace`.

### Task 6: Lifecycle actuator

**Files:**
- Create: `pkg/controller/lifecycle/actuator.go`, `pkg/controller/lifecycle/add.go`
- Test: `pkg/controller/lifecycle/actuator_test.go`

**Interfaces:**
- Consumes: `gpupool.Detect`, `gpuoperator.SecretData`, `foreign.Find`, `webhook.HasArgument`.
- Produces:

```go
type ShootClientFunc func(ctx context.Context, seed client.Client, namespace string) (client.Client, error)
func NewActuator(seed client.Client, shootClient ShootClientFunc) extension.Actuator
const ControllerName = "gpu-nvidia-lifecycle"
var DefaultAddOptions AddOptions // ControllerOptions, IgnoreOperationAnnotation
func AddToManager(ctx context.Context, mgr manager.Manager) error
```

- [ ] **Step 1: Write the failing tests** with a fake seed client. "Installed" means that our ManagedResource exists.

| Reconcile case | Expected |
|---|---|
| hibernation enabled, `status.isHibernated` false | success, nothing written, no shoot client requested |
| `providerConfig: {"a":1}` | error with code `ERR_CONFIGURATION_PROBLEM` |
| `providerConfig` `{}` or `null` | treated as not set |
| supported pool, nothing foreign | ManagedResource with `keepObjects` false; its secret holds 28 objects |
| no GPU pool, installed | ManagedResource deleted, returns without waiting |
| no GPU pool, not installed | success, nothing written |
| only an unsupported pool, installed | ManagedResource deleted |
| only an unknown pool, installed | ManagedResource kept |
| unsupported and unknown pool, installed | ManagedResource kept |
| only an unknown pool, not installed | nothing written |
| supported pool, ManagedResource has a deletion timestamp | plain error, no code |
| supported pool, GRM Deployment without the argument or missing | plain error, nothing written |
| supported pool, foreign installation, not installed | success, nothing written |
| supported pool, installed | foreign check isn't called, ManagedResource updated |
| system component pool with a taint | its toleration is in the rendered operator Deployment |

Other operations: `Delete` removes the ManagedResource, waits, and never updates it first; `ForceDelete` returns without waiting; `Migrate` sets `keepObjects` true before deleting; `Restore` writes the ManagedResource like `Reconcile`.

- [ ] **Step 2:** The tests fail to compile.
- [ ] **Step 3:** Implement in the order of the spec's section "Reconcile". Use `extensionscontroller.IsHibernationEnabled`, `gardenerutils.ExtractSystemComponentsTolerations`, `managedresources.CreateForShoot` with origin `constants.ExtensionName`, and a wait of 2 minutes in `Delete` and `Migrate`. No `Resync`, no lifecycle settings.
- [ ] **Step 4:** Tests pass. Commit `feat: install and remove the GPU Operator`.

### Task 7: Node check

**Files:**
- Create: `pkg/controller/healthcheck/node.go`, `pkg/controller/healthcheck/tracker.go`
- Test: `pkg/controller/healthcheck/node_test.go`

**Interfaces:**
- Consumes: `gpupool.Detect`, `gpupool.MachineTypeGPUs`, `foreign.Find`.
- Produces: `NewNodeCheck(deadline time.Duration, clock clock.PassiveClock) healthcheck.HealthCheck`. The returned type is a pointer and implements the library's `SourceClient` and `TargetClient`. The tracker is a pointer inside it, because the library copies the check for every run.

- [ ] **Step 1: Write the failing tests** with fake clients and a fake clock, deadline 15 minutes:

| Case | Expected |
|---|---|
| no supported pool, or no nodes | `True` |
| node with 4 of 4 GPUs | `True` |
| new `Ready` node without GPUs | `Progressing`, threshold at least 1 year |
| the same node after 14 min / 15 min | `Progressing` / `False` with node and pool in the text |
| node that worked for a week, now 3 of 4 | `Progressing` first, `False` after 15 min |
| capacity 3 and allocatable 3, machine type has 4 | not working |
| node B joins 14 min after node A, A gets its GPUs at 14 min | `Progressing` until 29 min |
| broken node past its deadline, another node not `Ready` | `True`; `False` again once all nodes are `Ready`, without a new 15 min |
| node with deletion timestamp or condition `Terminating=True` | skipped |
| node in the pool whose own machine type has no GPU | skipped |
| cordoned node without GPUs | judged like any other |
| driver pod in `ImagePullBackOff` | `False`, the text contains the image |
| no driver pod on the node | `False`, the text says the node may not have been recognised |
| ManagedResource missing and a foreign installation found | `True` |
| listing nodes fails | error; the deadline continues afterwards |
| node is gone | its entry leaves the tracker |

- [ ] **Step 2:** The tests fail to compile.
- [ ] **Step 3:** Implement. Nodes are matched through `worker.gardener.cloud/pool` and `node.kubernetes.io/instance-type`. Driver pods have the label `app.kubernetes.io/component=nvidia-driver`. If more than 5 nodes are broken, name 5 and give the total.
- [ ] **Step 4:** Tests pass with `-race`. Commit `feat: report GPU nodes that don't offer their GPUs`.

### Task 8: Installation check and registration

**Files:**
- Create: `pkg/controller/healthcheck/installation.go`, `pkg/controller/healthcheck/add.go`
- Test: `pkg/controller/healthcheck/installation_test.go`

**Interfaces:**
- Consumes: Task 7, `foreign.Find`, `osversions.Listed`, `osversions.Supported`.
- Produces: `NewInstallationCheck(deadline time.Duration) healthcheck.HealthCheck`, `healthcheck.ControllerName = "gpu-nvidia-healthcheck"`, `healthcheck.DefaultAddOptions` (controller options, `NodeDeadline time.Duration`), `healthcheck.AddToManager`.

- [ ] **Step 1: Write the failing tests:**

| Case | Expected |
|---|---|
| no GPU pool, not installed | `True` |
| foreign installation, not installed | `False`, names the objects, nothing else in the text |
| second `ClusterPolicy`, installed | `False`, names it |
| unsupported pool | `False`, names pool, OS and architecture |
| unsupported and supported pool | the text also warns about mixed operating systems |
| unlisted version, pool with zero nodes | `False`, with the version and the newest supported one |
| unlisted version, node with this version in `osImage` offers all its GPUs | not reported |
| supported pool, ManagedResource missing | `Progressing`, threshold 15 min |
| `ClusterPolicy` missing, without state, or reason `ReconcileFailed`, installed | `Progressing`, threshold 15 min, with the operator's message |
| `ClusterPolicy` with reason `OperandNotReady` | `True` |
| only an unknown pool, installed, `ClusterPolicy` without state | `Progressing` |
| unlisted version **and** `ReconcileFailed` | `False`, both messages |
| shoot API error | error |

- [ ] **Step 2:** The tests fail to compile.
- [ ] **Step 3:** Implement. `add.go` registers the node check for `EveryNodeReady` and the installation check for `SystemComponentsHealthy` through `healthcheck.DefaultRegistration` with a sync period of 30 s, and no `CheckManagedResource`, with a comment why.
- [ ] **Step 4:** Tests pass. Commit `feat: report installation problems`.

### Task 9: Wiring, deployment chart and registration

**Files:**
- Modify: `cmd/gardener-extension-gpu-nvidia/app/{app,options}.go`, `.github/workflows/ci.yaml` (job `chart`)
- Create: `charts/gardener-extension-gpu-nvidia/` (`Chart.yaml`, `values.yaml`, templates), `example/extension.yaml`, `example/shoot.yaml`
- Test: `cmd/.../app/app_test.go`, `charts/gardener-extension-gpu-nvidia/chart_test.go`

**Interfaces:**
- Consumes: `lifecycle.AddToManager`, `healthcheck.AddToManager`, `webhook.New`.
- Produces: the flag `--gpu-node-deadline` (default `15m`) and the chart values `image.{repository,tag,pullPolicy}`, `replicaCount` (2), `resources`, `vpa.enabled`, `logLevel`, `gpuNodeDeadline` (`15m`), `controllers.*`, `webhookConfig.*`, `gardener.version`.

- [ ] **Step 1: Write the failing tests** that render the chart with Helm's Go library:
  - `gardener.version` `v1.146.9` fails with a message that names v1.147.0; `v1.147.0`, `v1.156.1`, `v1.157.0-dev-abc123` and an empty value render
  - tag `v0.1.0@sha256:<64 hex>` gives `repository:v0.1.0@sha256:...`
  - the pod has `runAsNonRoot`, `readOnlyRootFilesystem: true`, all capabilities dropped, seccomp `RuntimeDefault`, an emptyDir at the webhook certificate directory, liveness and readiness probes
  - its labels allow DNS, the runtime API server and `to-all-shoots-kube-apiserver-tcp-443`, and **not** `to-public-networks`
  - the Service name equals `gardener-extension-` + `constants.ExtensionType`
  - no rule in the ClusterRole contains `*`, and `deployments` allows only `get`
  - every `--flag` in the Deployment exists on `app.NewCommand()`
- [ ] **Step 2:** The tests fail.
- [ ] **Step 3:** Write the chart after agent-sandbox's, wire controllers and webhook, and write the examples. `example/extension.yaml` leaves `autoEnable` out, with a commented line that shows it.
- [ ] **Step 4:** Tests, `helm lint` and `helm template` with 1 and 2 replicas pass. Commit `feat: add deployment chart and registration`.

### Task 10: Integration tests

**Files:**
- Create: `test/integration/suite_test.go`, `test/integration/operator_test.go` (build tag `integration`)
- Modify: `Makefile` (`test-integration`), `.github/workflows/ci.yaml` (job `integration`)

**Interfaces:**
- Consumes: `lifecycle.NewActuator`, `gpuoperator`, `foreign.Find`, and GRM's `managedresource.Reconciler` from `pkg/resourcemanager/controller/managedresource`, with target namespaces `kube-system` and `gpu-operator`.

- [ ] **Step 1: Write the tests**, one API server as seed and shoot, Kubernetes 1.37:
  - after `Reconcile`, the ManagedResource becomes `ResourcesApplied=True`, and the 8 CRDs, the `ClusterPolicy` and the namespace exist
  - after the last GPU pool is gone, the `ClusterPolicy` and the operator Deployment disappear and the 8 CRDs stay
  - after that, `foreign.Find` returns nothing, and a new GPU pool installs again
  - a CRD without our origin blocks the installation and keeps its content
  - with a GRM whose target namespaces lack `gpu-operator`, `Delete` still finishes
  - after `Migrate`, the ManagedResource is gone and the `ClusterPolicy` still exists
- [ ] **Step 2:** `go vet -tags integration ./test/...` passes locally. Don't start envtest locally.
- [ ] **Step 3:** Push and read the CI result. envtest has no namespace controller, so assert on the deletion timestamp of the namespace, not on its absence. Fix code or tests until the job is green. Commit `test: cover the operator's lifecycle against an API server`.

### Task 11: Tests on kind

**Files:**
- Create: `test/e2e/run.sh`, `test/e2e/manifests/` (GRM, `Cluster`, `Extension`, namespace, `gardener` secret), `test/e2e/e2e_test.go` (build tag `e2e`), `test/e2e/mockgpu/`
- Modify: `.github/workflows/ci.yaml` (jobs `e2e` and `e2e-mock-gpu`, the second with `continue-on-error: true`)

**Interfaces:**
- Consumes: the image from Task 1, the chart from Task 9, `gpuoperator.Objects` with `ExtraValues` for the mock GPU.

- [ ] **Step 1: `e2e`.** The kind cluster is seed and shoot. `run.sh` exits with an error unless `CI=true`, so nobody starts it by accident. It installs the CRDs from the gardener module, the extension through its chart, and GRM v1.156.1 in the labelled control plane namespace with the three default target namespaces. The worker node gets the labels that NFD and Gardener would set, with kernel `0.0.0-e2e`. Assertions:
  - the GRM Deployment has our argument, although it was created without it
  - the ManagedResource becomes healthy
  - a driver pod asks for `ghcr.io/gardenlinux/gardenlinux-nvidia-installer/1.31.0/driver:580-0.0.0-e2e-gardenlinux0`
  - the Extension's condition `EveryNodeReady` is `Progressing`, then `False` with that image in the text (deadline set to `1m`)
  - after the GPU pool is removed from the `Cluster`, the operator is gone and the 8 CRDs remain
  - the extension's log has no "forbidden"
- [ ] **Step 2: `e2e-mock-gpu`.** Install `oci://ghcr.io/nvidia/k8s-test-infra/chart/nvml-mock` at a pinned version, apply `gpuoperator.Objects` with the overrides from NVIDIA's guide (`driver.enabled: false`, `toolkit.enabled: false`, and the environment variables listed there), and wait until the node offers `nvidia.com/gpu`.
- [ ] **Step 3:** Push, read the CI logs, and iterate until `e2e` is green. Write down in the PR whether `e2e-mock-gpu` is stable. Commit `test: run the extension with the real GPU Operator on kind`.

### Task 12: Release, daily scan and README

**Files:**
- Create: `.github/workflows/release.yaml`, `.github/workflows/scan.yaml`, `README.md`, `SECURITY.md`, `NOTICE.md`

**Interfaces:**
- Consumes: everything above.

- [ ] **Step 1: `release.yaml`** on tags `v*`. It first checks that the tag matches `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$` and that its commit is on `main`. Then, each step only after the one before: the CI jobs `test`, `integration`, `chart` and `e2e` (reuse `ci.yaml` through `workflow_call`); build both platforms once, without cache; grype on both; push exactly the scanned build and compare digests; write `v0.1.0@sha256:...` into the chart's `values.yaml`; `helm package` and `helm push`; `cosign sign` image and chart by digest; `actions/attest` for provenance and SBOM; `cosign verify` of both with the identity `https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/.github/workflows/release.yaml@<ref>` and the issuer `https://token.actions.githubusercontent.com`; `gh release create` with `extension.yaml` (chart by tag and digest) and the verification commands. No `latest` tag.
- [ ] **Step 2: `scan.yaml`** daily and on demand: grype on the newest release's image, govulncheck on `main`, and `go run ./hack/osversions --check`. On a finding it opens an issue, or comments on the open one, and fails.
- [ ] **Step 3: README.** What it does, requirements, how to register it and enable it in a Shoot, every point from the spec's section "What operators must know", how to verify signatures, and how to update the chart and the OS list. `NOTICE.md` names the embedded NVIDIA and NFD chart and the copied Gardener code.
- [ ] **Step 4:** `actionlint` and `zizmor` report nothing on the workflows. Commit `feat: add release workflow, daily scan and README`.

### Task 13: Final review and v0.1.0

- [ ] **Step 1:** Review the whole branch independently: correctness against the spec, security, tests, and private names. Fix what is confirmed and get CI green.
- [ ] **Step 2:** Mark the PR ready and merge it. CI on `main` is green.
- [ ] **Step 3:** Tag `v0.1.0` on `main`, push the tag, and watch the release workflow. The release notes say that it hasn't run on a real GPU node yet.
- [ ] **Step 4:** Verify from outside: both signatures, the digest in `extension.yaml`, `helm pull` of the chart, a fresh grype scan with no findings. While the packages are private, anonymous access fails. Then ask the maintainer to make both packages public, and verify again.
