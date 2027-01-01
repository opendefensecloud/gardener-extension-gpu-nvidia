// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck_test

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	extensionshealthcheck "github.com/gardener/gardener/extensions/pkg/controller/healthcheck"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	testclock "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/healthcheck"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	unlistedVersion   = "2150.99.0"
	unlistedOSImage   = "Garden Linux 2150.99.0"
	notInstalledYet   = "isn't installed yet"
	mixedSystems      = "Don't mix"
	missingPolicy     = "no ClusterPolicy cluster-policy"
	unprocessedPolicy = "hasn't processed its ClusterPolicy"
)

var _ = Describe("Installation check", func() {
	var (
		check extensionshealthcheck.HealthCheck
		now   *testclock.FakePassiveClock
		shoot *testShoot

		armPool      = changed(pool("arm-pool", "four-gpus", "gardenlinux"), func(m *gardencorev1beta1.Machine) { m.Architecture = ptr.To("arm64") })
		noImagePool  = changed(pool("no-image-pool", "four-gpus", ""), func(m *gardencorev1beta1.Machine) { m.Image = nil })
		unlistedPool = changed(supportedPool, func(m *gardencorev1beta1.Machine) { m.Image.Version = ptr.To(unlistedVersion) })

		foreignPolicy    = shootObject("ClusterPolicy", "", "theirs")
		foreignNamespace = shootObject("Namespace", "", "gpu-operator")
		foreignNFD       = shootObject("Deployment", "tenant", "nfd-master", func(o *unstructured.Unstructured) {
			o.SetLabels(map[string]string{"app.kubernetes.io/name": "node-feature-discovery"})
		})
	)

	BeforeEach(func() {
		now = testclock.NewFakePassiveClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		check = healthcheck.NewInstallationCheck(deadline, now)
		shoot = newShoot("shoot--a--b")
		shoot.others = []client.Object{ourPolicy("ready")}
	})

	after := func(d time.Duration) { now.SetTime(now.Now().Add(d)) }

	expectHealthy := func(ctx context.Context) {
		GinkgoHelper()
		Expect(shoot.run(ctx, check)).To(Equal(&extensionshealthcheck.SingleCheckResult{Status: gardencorev1beta1.ConditionTrue}))
	}
	expectProgressing := func(ctx context.Context, details ...string) {
		GinkgoHelper()
		result, err := shoot.run(ctx, check)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(gardencorev1beta1.ConditionProgressing), result.Detail)
		Expect(result.Detail).To(containAll(details))
		// The library's timer starts again after every error, so it must never expire before the one of the check.
		Expect(result.ProgressingThreshold).To(HaveValue(BeNumerically(">=", year)))
	}
	expectBroken := func(ctx context.Context, details ...string) string {
		GinkgoHelper()
		result, err := shoot.run(ctx, check)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal(gardencorev1beta1.ConditionFalse), result.Detail)
		Expect(result.Detail).To(containAll(details))
		return result.Detail
	}
	expectError := func(ctx context.Context) {
		GinkgoHelper()
		result, err := shoot.run(ctx, check)
		Expect(err).To(MatchError(errServer))
		Expect(result).To(BeNil())
	}

	It("accepts a shoot whose operator is ready, and doesn't ask for its nodes", func(ctx SpecContext) {
		expectHealthy(ctx)
		Expect(shoot.requests).To(ConsistOf("list ClusterPolicyList", "list GPUClusterList", "get ClusterPolicy cluster-policy"))
	})

	DescribeTable("accepts a shoot without GPU pools and without our operator, and doesn't ask the shoot",
		func(ctx SpecContext, workers ...gardencorev1beta1.Worker) {
			shoot.installed = false
			shoot.others = []client.Object{foreignPolicy}
			shoot.workers = workers
			expectHealthy(ctx)
			Expect(shoot.requests).To(BeEmpty())
		},
		Entry("no pool"),
		Entry("a pool without GPUs", cpuPool),
		Entry("a pool with an unknown machine type", unknownPool),
	)

	Describe("other installations", func() {
		It("names their objects and reports nothing else if ours isn't installed", func(ctx SpecContext) {
			shoot.installed = false
			shoot.workers = []gardencorev1beta1.Worker{unlistedPool, unsupportedPool}
			shoot.others = []client.Object{foreignPolicy, foreignNFD, foreignNamespace}
			detail := expectBroken(ctx, "ClusterPolicy theirs, Deployment tenant/nfd-master, Namespace gpu-operator. "+
				"Remove them, or set disabled: true for the extension gpu-nvidia in the Shoot to keep them.")
			for _, other := range []string{"gpu-pool", "ubuntu-pool", unlistedVersion, notInstalledYet, mixedSystems, "cluster-policy"} {
				Expect(detail).NotTo(ContainSubstring(other))
			}
		})

		It("reports them if no GPU pool is supported, too", func(ctx SpecContext) {
			shoot.installed = false
			shoot.workers = []gardencorev1beta1.Worker{unsupportedPool}
			shoot.others = []client.Object{foreignPolicy}
			detail := expectBroken(ctx, "ClusterPolicy theirs", "can't serve its GPU worker pools", "Garden Linux on amd64",
				"Set disabled: true for the extension gpu-nvidia in the Shoot.")
			Expect(detail).NotTo(ContainSubstring("ubuntu"))

			By("not advising to remove GPUs that work, because nothing would be installed then")
			Expect(detail).NotTo(ContainSubstring("Remove them"))
		})

		DescribeTable("reports a second one after the installation of ours", func(ctx SpecContext, kind string) {
			shoot.others = append(shoot.others, shootObject(kind, "", "theirs"))
			Expect(expectBroken(ctx, kind+" theirs")).NotTo(ContainSubstring("cluster-policy"))
		},
			Entry("ClusterPolicy", "ClusterPolicy"),
			Entry("GPUCluster", "GPUCluster"),
		)

		It("accepts NFD after the installation of ours", func(ctx SpecContext) {
			shoot.others = append(shoot.others, foreignNFD)
			expectHealthy(ctx)
		})

		It("evaluates the rest, too, if ours is installed", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{unlistedPool, unsupportedPool}
			shoot.others = []client.Object{foreignPolicy}
			expectBroken(ctx, "ClusterPolicy theirs", "ubuntu-pool", unlistedVersion, missingPolicy)
		})

		It("limits the number of names", func(ctx SpecContext) {
			for i := range 21 {
				shoot.others = append(shoot.others, shootObject("ClusterPolicy", "", fmt.Sprintf("theirs-%02d", i)))
			}
			Expect(expectBroken(ctx, "theirs-00", "theirs-19 and more")).NotTo(ContainSubstring("theirs-20"))

			By("reading only the first ones if there are very many")
			for i := range 50 {
				shoot.others = append(shoot.others, shootObject("ClusterPolicy", "", fmt.Sprintf("theirs-%02d", i+21)))
			}
			Expect(expectBroken(ctx, "theirs-00", "theirs-19 and more")).NotTo(ContainSubstring("theirs-20"))
		})
	})

	Describe("unsupported pools", func() {
		DescribeTable("names the pool, its operating system and its architecture",
			func(ctx SpecContext, worker gardencorev1beta1.Worker, expected string) {
				shoot.installed = false
				shoot.workers = []gardencorev1beta1.Worker{cpuPool, worker}
				Expect(expectBroken(ctx, expected)).NotTo(Or(ContainSubstring(mixedSystems), ContainSubstring(notInstalledYet), ContainSubstring("cpu-pool")))

				By("warning about the mix if there is a supported pool, too")
				shoot.installed = true
				shoot.workers = append(shoot.workers, supportedPool)
				Expect(expectBroken(ctx, expected, mixedSystems)).NotTo(ContainSubstring("gpu-pool"))
			},
			Entry("another operating system", unsupportedPool, "ubuntu-pool (ubuntu on amd64)"),
			Entry("another architecture", armPool, "arm-pool (gardenlinux on arm64)"),
			Entry("no image", noImagePool, "no-image-pool (unknown on amd64)"),
		)

		It("names all of them", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{unsupportedPool, armPool}
			expectBroken(ctx, "ubuntu-pool", "arm-pool")
		})
	})

	Describe("OS versions without a driver", func() {
		BeforeEach(func() {
			shoot.workers = []gardencorev1beta1.Worker{cpuPool, unlistedPool}
		})

		unlistedNode := func(changes ...func(*corev1.Node)) *corev1.Node {
			return node("a", 4, append([]func(*corev1.Node){withOSImage(unlistedOSImage)}, changes...)...)
		}

		It("names the version and the supported ones, even if the pool has no nodes", func(ctx SpecContext) {
			expectBroken(ctx, append(osversions.Supported(), "gpu-pool ("+unlistedVersion+")")...)
		})

		It("reports a pool without a version", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{changed(supportedPool, func(m *gardencorev1beta1.Machine) { m.Image.Version = nil })}
			shoot.nodes = []*corev1.Node{unlistedNode(withOSImage(""))}
			expectBroken(ctx, "gpu-pool (unknown)")
		})

		It("accepts a version if a node with it offers all its GPUs", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("b", 0, withOSImage(unlistedOSImage)), unlistedNode()}
			expectHealthy(ctx)
		})

		DescribeTable("isn't convinced by", func(ctx SpecContext, change func(*corev1.Node)) {
			shoot.nodes = []*corev1.Node{unlistedNode(change)}
			expectBroken(ctx, unlistedVersion)
		},
			Entry("a node that offers some of its GPUs", offering(3)),
			Entry("a node with another version", withOSImage("Garden Linux 2150.19.0")),
			Entry("a node with a longer version", withOSImage("Garden Linux 2150.99.01")),
			Entry("a node with a version that ends the same", withOSImage("Garden Linux 12150.99.0")),
			Entry("a node of another pool", inPool("cpu-pool")),
			Entry("a node whose own machine type has no GPU", func(n *corev1.Node) {
				withMachineType("no-gpu")(n)
				offering(0)(n)
			}),
			Entry("a node whose own machine type is unknown", withMachineType("not-in-the-cloudprofile")),
		)

		It("judges every pool by its own nodes", func(ctx SpecContext) {
			second := *unlistedPool.DeepCopy()
			second.Name = "second-pool"
			shoot.workers = append(shoot.workers, second)
			shoot.nodes = []*corev1.Node{unlistedNode()}
			Expect(expectBroken(ctx, "second-pool")).NotTo(ContainSubstring("gpu-pool"))
		})
	})

	Describe("our operator", func() {
		It("waits for the installation", func(ctx SpecContext) {
			shoot.installed = false
			shoot.others = nil
			expectProgressing(ctx, notInstalledYet)
		})

		It("waits for the installation in a shoot that never had a GPU Operator", func(ctx SpecContext) {
			shoot.installed = false
			shoot.others = nil
			shoot.withoutCRDs = true
			expectProgressing(ctx, notInstalledYet)
		})

		It("waits for the ClusterPolicy", func(ctx SpecContext) {
			shoot.others = nil
			expectProgressing(ctx, missingPolicy)
		})

		It("waits for the CRDs", func(ctx SpecContext) {
			shoot.others = nil
			shoot.withoutCRDs = true
			expectProgressing(ctx, missingPolicy)
		})

		It("looks for the ClusterPolicy that we install", func() {
			objects, err := gpuoperator.Objects(gpuoperator.Config{KubernetesVersion: "1.37.0"})
			Expect(err).NotTo(HaveOccurred())
			var names []string
			for _, object := range objects {
				if object.GetKind() == "ClusterPolicy" {
					names = append(names, object.GetName())
				}
			}
			Expect(names).To(ConsistOf(ourPolicy("").GetName()))
		})

		It("waits for the operator to process the ClusterPolicy", func(ctx SpecContext) {
			shoot.others = []client.Object{ourPolicy("")}
			expectProgressing(ctx, unprocessedPolicy)
		})

		It("reports the operator's own error", func(ctx SpecContext) {
			shoot.others = []client.Object{ourPolicy("notReady", failure("ReconcileFailed", "Failed to reconcile state-driver: broken")...)}
			expectProgressing(ctx, "Failed to reconcile state-driver: broken")
		})

		It("doesn't mind that the operator isn't ready, which is normal after every chart update", func(ctx SpecContext) {
			shoot.others = []client.Object{ourPolicy("notReady", failure("OperandNotReady", "ClusterPolicy is not ready; states not ready: [state-driver]")...)}
			expectHealthy(ctx)
		})

		It("checks an operator that stays because of an unknown machine type", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{unknownPool}
			expectHealthy(ctx)
			shoot.others = []client.Object{ourPolicy("")}
			expectProgressing(ctx, unprocessedPolicy)
		})

		// Our ManagedResource exists until the resource manager has deleted all its objects.
		It("doesn't miss the ClusterPolicy while the operator is removed after the last GPU pool", func(ctx SpecContext) {
			shoot.others = nil
			shoot.workers = []gardencorev1beta1.Worker{cpuPool}
			expectHealthy(ctx)

			By("still reporting an unsupported pool")
			shoot.workers = []gardencorev1beta1.Worker{cpuPool, unsupportedPool}
			Expect(expectBroken(ctx, "ubuntu-pool")).NotTo(ContainSubstring("ClusterPolicy"))
		})
	})

	Describe("deadline", func() {
		stuck := func() []client.Object {
			return []client.Object{ourPolicy("notReady", failure("ReconcileFailed", "state-driver: broken")...)}
		}

		It("gives the operator 15 minutes to work", func(ctx SpecContext) {
			shoot.others = stuck()
			expectProgressing(ctx, "state-driver: broken")
			after(14 * time.Minute)
			expectProgressing(ctx, "state-driver: broken")
			after(time.Minute)
			expectBroken(ctx, "state-driver: broken")
		})

		It("goes on while the shoot doesn't answer, and stays over", func(ctx SpecContext) {
			shoot.others = stuck()
			expectProgressing(ctx)
			after(14 * time.Minute)
			shoot.failing = "get ClusterPolicy cluster-policy"
			expectError(ctx)
			after(time.Minute)
			shoot.failing = ""
			expectBroken(ctx)

			shoot.failing = "list ClusterPolicyList"
			expectError(ctx)
			shoot.failing = ""
			expectBroken(ctx)
		})

		It("starts with the problem and not with an error before it", func(ctx SpecContext) {
			shoot.failing = "list ClusterPolicyList"
			expectError(ctx)
			after(time.Hour)
			shoot.failing = ""
			shoot.others = stuck()
			expectProgressing(ctx)
		})

		It("goes on if the problem changes", func(ctx SpecContext) {
			shoot.others = []client.Object{ourPolicy("")}
			expectProgressing(ctx, unprocessedPolicy)
			after(deadline)
			shoot.others = stuck()
			expectBroken(ctx, "state-driver: broken")
		})

		DescribeTable("starts again after", func(ctx SpecContext, change func()) {
			shoot.others = stuck()
			expectProgressing(ctx)
			after(deadline)
			before := *shoot
			change()
			_, err := shoot.run(ctx, check)
			Expect(err).NotTo(HaveOccurred())

			*shoot = before
			expectProgressing(ctx)
		},
			Entry("the operator worked", func() { shoot.others = []client.Object{ourPolicy("ready")} }),
			Entry("the shoot had no GPU pool", func() {
				shoot.installed = false
				shoot.workers = []gardencorev1beta1.Worker{cpuPool}
			}),
			Entry("the operator was removed with the last GPU pool", func() { shoot.workers = []gardencorev1beta1.Worker{cpuPool} }),
			Entry("the shoot had another installation and not ours", func() {
				shoot.installed = false
				shoot.others = []client.Object{foreignPolicy}
			}),
			// Gardener changes this only when the wake-up is done. Until then, no pod of the operator may be running.
			Entry("the shoot woke up", func() { shoot.isHibernated = true }),
		)

		It("starts again for a new installation", func(ctx SpecContext) {
			shoot.others = stuck()
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
			shoot.installation = "another"
			expectProgressing(ctx)
		})

		It("tells shoots apart", func(ctx SpecContext) {
			shoot.others = stuck()
			expectProgressing(ctx)
			after(deadline)

			first := shoot
			shoot = newShoot("shoot--c--d")
			expectProgressing(ctx, missingPolicy)
			shoot = first
			expectBroken(ctx)
		})
	})

	Describe("a failed apply of our objects", func() {
		const applyError = `error during apply of object "v1/ServiceAccount/gpu-operator/gpu-operator": admission webhook "policy.example.com" denied the request`

		BeforeEach(func() {
			shoot.others = nil
			shoot.applied = gardencorev1beta1.Condition{Status: gardencorev1beta1.ConditionFalse, Reason: "ApplyFailed", Message: applyError}
		})

		// gardenlet doesn't look at the ManagedResource while we report something, so nobody else would name the cause.
		DescribeTable("is named as the cause if the operator doesn't work", func(ctx SpecContext, expected string, others ...client.Object) {
			shoot.others = others
			expectProgressing(ctx, expected, applyError)
		},
			Entry("no ClusterPolicy", missingPolicy),
			Entry("a ClusterPolicy without a state", unprocessedPolicy, ourPolicy("")),
			Entry("an error of the operator", "state-driver: broken", ourPolicy("notReady", failure("ReconcileFailed", "state-driver: broken")...)),
		)

		It("is named in a shoot without the CRDs, too", func(ctx SpecContext) {
			shoot.withoutCRDs = true
			expectProgressing(ctx, missingPolicy, applyError)
		})

		// It keeps the reason and the message of the failure for that time.
		DescribeTable("is still named while the resource manager tries again", func(ctx SpecContext, reason string) {
			shoot.applied.Status = gardencorev1beta1.ConditionProgressing
			shoot.applied.Reason = reason
			expectProgressing(ctx, missingPolicy, applyError)
		},
			Entry("to apply them", "ApplyFailed"),
			Entry("to delete old ones", "DeletionFailed"),
		)

		It("is named if it has another reason", func(ctx SpecContext) {
			shoot.applied.Reason = "CannotReadSecret"
			shoot.applied.Message = `secrets "gpu-operator" not found`
			expectProgressing(ctx, missingPolicy, shoot.applied.Message)
		})

		It("is named together with other problems", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{unlistedPool}
			expectBroken(ctx, unlistedVersion, missingPolicy, applyError)
		})

		It("is named together with an unsupported pool, even if the operator works", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{supportedPool, unsupportedPool}
			shoot.others = []client.Object{ourPolicy("ready")}
			expectBroken(ctx, "ubuntu-pool", applyError)
		})

		It("is left to gardenlet if there is no other problem", func(ctx SpecContext) {
			shoot.others = []client.Object{ourPolicy("ready")}
			expectHealthy(ctx)
		})

		DescribeTable("isn't assumed", func(ctx SpecContext, status gardencorev1beta1.ConditionStatus, reason, message string) {
			shoot.applied = gardencorev1beta1.Condition{Status: status, Reason: reason, Message: message}
			result, err := shoot.run(ctx, check)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Detail).To(HaveSuffix(missingPolicy + "."))
		},
			Entry("before the first apply", gardencorev1beta1.ConditionStatus(""), "", ""),
			Entry("during the first apply", gardencorev1beta1.ConditionProgressing, "ApplyProgressing", "The resources are currently being reconciled."),
			Entry("after an apply", gardencorev1beta1.ConditionTrue, "ApplySucceeded", "All resources are applied."),
			Entry("during the removal", gardencorev1beta1.ConditionProgressing, "DeletionPending", "The resources are currently being deleted."),
		)
	})

	// The user of the shoot can write these texts, and they end up in the Shoot.
	DescribeTable("shortens a long text", func(ctx SpecContext, prefix string, setUp func(text string)) {
		// The cut is in the middle of a character.
		setUp("Error: " + strings.Repeat("ü", 10_000))
		result, err := shoot.run(ctx, check)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Detail).To(ContainSubstring(prefix + "Error: üü"))
		Expect(result.Detail).To(ContainSubstring("ü…"))
		Expect(len(result.Detail)).To(BeNumerically("<", 1000))
		Expect(utf8.ValidString(result.Detail)).To(BeTrue())
	},
		Entry("of the operator", "The GPU Operator reports an error: ", func(text string) {
			shoot.others = []client.Object{ourPolicy("notReady", failure("ReconcileFailed", text)...)}
		}),
		Entry("of the resource manager", "Gardener's resource manager reports an error: ", func(text string) {
			shoot.others = nil
			shoot.applied = gardencorev1beta1.Condition{Status: gardencorev1beta1.ConditionFalse, Reason: "ApplyFailed", Message: text}
		}),
	)

	Describe("several problems", func() {
		BeforeEach(func() {
			shoot.others = []client.Object{ourPolicy("notReady", failure("ReconcileFailed", "broken")...)}
		})

		It("joins the messages, and False wins", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{unlistedPool}
			expectBroken(ctx, unlistedVersion, "broken")
		})

		It("returns an error even if something else is broken for sure", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{supportedPool, unsupportedPool}
			shoot.failing = "get ClusterPolicy cluster-policy"
			expectError(ctx)
		})
	})

	Describe("errors", func() {
		DescribeTable("returns the error", func(ctx SpecContext, request string) {
			shoot.workers = []gardencorev1beta1.Worker{unlistedPool}
			shoot.failing = request
			expectError(ctx)
		},
			Entry("Cluster", "get Cluster"),
			Entry("ManagedResource", "get ManagedResource"),
			Entry("other installations", "list ClusterPolicyList"),
			Entry("nodes", "list NodeList worker.gardener.cloud/pool in (gpu-pool)"),
			Entry("our ClusterPolicy", "get ClusterPolicy cluster-policy"),
		)

		It("returns an error if the Cluster has no CloudProfile", func(ctx SpecContext) {
			shoot.machineTypes = nil
			result, err := shoot.run(ctx, check)
			Expect(err).To(MatchError(ContainSubstring("CloudProfile")))
			Expect(result).To(BeNil())
		})
	})
})

// changed returns a copy of the worker pool with another machine.
func changed(worker gardencorev1beta1.Worker, change func(*gardencorev1beta1.Machine)) gardencorev1beta1.Worker {
	worker = *worker.DeepCopy()
	change(&worker.Machine)
	return worker
}

// shootObject returns an object in the shoot. Without changes, it isn't ours.
func shootObject(kind, namespace, name string, changes ...func(*unstructured.Unstructured)) *unstructured.Unstructured {
	o := &unstructured.Unstructured{}
	o.SetAPIVersion(map[string]string{
		"ClusterPolicy": "nvidia.com/v1",
		"GPUCluster":    "nvidia.com/v1alpha1",
		"Deployment":    "apps/v1",
		"Namespace":     "v1",
	}[kind])
	o.SetKind(kind)
	o.SetNamespace(namespace)
	o.SetName(name)
	for _, change := range changes {
		change(o)
	}
	return o
}

// ourPolicy returns the ClusterPolicy that we install. Without a state, the operator hasn't processed it.
func ourPolicy(state string, conditions ...any) *unstructured.Unstructured {
	return shootObject("ClusterPolicy", "", "cluster-policy", func(o *unstructured.Unstructured) {
		o.SetAnnotations(map[string]string{"resources.gardener.cloud/origin": "shoot--a--b/extension-gpu-nvidia"})
		if state != "" {
			o.Object["status"] = map[string]any{"state": state, "namespace": "gpu-operator", "conditions": conditions}
		}
	})
}

// failure returns the conditions that the operator sets when something is wrong.
func failure(reason, message string) []any {
	return []any{
		map[string]any{"type": "Ready", "status": "False", "reason": "Error", "message": "", "lastTransitionTime": "2026-01-01T00:00:00Z"},
		map[string]any{"type": "Error", "status": "True", "reason": reason, "message": message, "lastTransitionTime": "2026-01-01T00:00:00Z"},
	}
}

// offering sets the number of GPUs that the node offers, and leaves its capacity as it is.
func offering(count int64) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Status.Allocatable[gpus] = *resource.NewQuantity(count, resource.DecimalSI) }
}

func withOSImage(osImage string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Status.NodeInfo.OSImage = osImage }
}
