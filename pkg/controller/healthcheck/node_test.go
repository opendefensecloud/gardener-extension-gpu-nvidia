// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	extensionshealthcheck "github.com/gardener/gardener/extensions/pkg/controller/healthcheck"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/go-logr/logr/funcr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	gomegatypes "github.com/onsi/gomega/types"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	testclock "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/healthcheck"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	deadline = 15 * time.Minute
	week     = 7 * 24 * time.Hour
	year     = 365 * 24 * time.Hour
	gpus     = corev1.ResourceName("nvidia.com/gpu")
)

var (
	cpuPool         = pool("cpu-pool", "no-gpu", "gardenlinux")
	supportedPool   = pool("gpu-pool", "four-gpus", "gardenlinux")
	unsupportedPool = pool("ubuntu-pool", "four-gpus", "ubuntu")
	unknownPool     = pool("unknown-pool", "not-in-the-cloudprofile", "gardenlinux")

	errServer = errors.New("the server doesn't answer")
)

var _ = Describe("Node check", func() {
	var (
		check extensionshealthcheck.HealthCheck
		now   *testclock.FakePassiveClock
		shoot *testShoot
	)

	BeforeEach(func() {
		now = testclock.NewFakePassiveClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		check = healthcheck.NewNodeCheck(deadline, now)
		shoot = newShoot("shoot--a--b")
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
		// The library turns Progressing into False without a threshold, or once it has passed.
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

	Describe("healthy shoots", func() {
		It("doesn't ask the shoot if no pool is supported", func(ctx SpecContext) {
			shoot.workers = []gardencorev1beta1.Worker{cpuPool, unsupportedPool, unknownPool}
			shoot.nodes = []*corev1.Node{node("a", 0, inPool("ubuntu-pool")), node("b", 0, inPool("unknown-pool"))}
			expectHealthy(ctx)
			after(week)
			expectHealthy(ctx)
			Expect(shoot.requests).To(BeEmpty())
		})

		It("accepts a pool without nodes", func(ctx SpecContext) {
			expectHealthy(ctx)
		})

		It("accepts a node that offers all its GPUs, and doesn't ask for more than the nodes of GPU pools", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 4), cpuNode("cpu")}
			expectHealthy(ctx)
			Expect(shoot.requests).To(Equal([]string{"list NodeList worker.gardener.cloud/pool in (gpu-pool)"}))
		})
	})

	Describe("deadline", func() {
		It("gives a new node 15 minutes", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 4), node("new", 0)}
			expectProgressing(ctx, "new", "gpu-pool", "0 of 4", "15m")
			after(14 * time.Minute)
			expectProgressing(ctx, "new")
			after(time.Minute)
			expectBroken(ctx, "new", "gpu-pool", "0 of 4", "15m")
			after(week)
			expectBroken(ctx, "new")
		})

		It("gives a node that loses a GPU after a week 15 minutes, too", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 4)}
			expectHealthy(ctx)
			after(week)
			expectHealthy(ctx)

			shoot.nodes = []*corev1.Node{node("a", 3, withCapacity(4))}
			expectProgressing(ctx, "3 of 4")
			after(14 * time.Minute)
			expectProgressing(ctx)
			after(time.Minute)
			expectBroken(ctx, "3 of 4")
		})

		It("compares with the machine type, not with the capacity", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 3, withCapacity(3))}
			expectProgressing(ctx, "3 of 4")
			after(deadline)
			expectBroken(ctx, "3 of 4")
		})

		It("has a time of its own for every node", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)

			after(14 * time.Minute)
			shoot.nodes = []*corev1.Node{node("a", 4), node("b", 0)}
			expectProgressing(ctx)
			after(14 * time.Minute)
			expectProgressing(ctx)
			after(time.Minute)
			expectBroken(ctx)
		})

		It("starts again if the node offered all its GPUs in between", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(14 * time.Minute)
			shoot.nodes = []*corev1.Node{node("a", 4)}
			expectHealthy(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(14 * time.Minute)
			expectProgressing(ctx)
			after(time.Minute)
			expectBroken(ctx)
		})

		It("starts when the node is ready for the first time", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0, notReady)}
			expectHealthy(ctx)
			after(time.Hour)
			expectHealthy(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
		})

		It("starts again for a new node with an old name", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0, func(n *corev1.Node) { n.UID = "another" })}
			expectProgressing(ctx)
		})

		It("forgets a node that is gone", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			shoot.nodes = nil
			expectHealthy(ctx)

			// Not realistic with the same UID, but it shows that the entry is gone.
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
		})

		It("forgets the nodes of a pool that isn't supported anymore", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			shoot.workers = []gardencorev1beta1.Worker{cpuPool}
			expectHealthy(ctx)

			shoot.workers = []gardencorev1beta1.Worker{supportedPool}
			expectProgressing(ctx)
		})

		It("tells shoots apart", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)

			first := shoot
			shoot = newShoot("shoot--c--d")
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			shoot.nodes = nil
			expectHealthy(ctx)

			shoot = first
			expectBroken(ctx)
		})

		It("works for several shoots at the same time", func(ctx SpecContext) {
			var wg sync.WaitGroup
			for i := range 20 {
				wg.Go(func() {
					defer GinkgoRecover()
					s := newShoot(fmt.Sprintf("shoot--a--%d", i))
					s.nodes = []*corev1.Node{node("a", int64(i%2)*4)}
					want := []gardencorev1beta1.ConditionStatus{gardencorev1beta1.ConditionProgressing, gardencorev1beta1.ConditionTrue}[i%2]
					for range 5 {
						result, err := s.run(ctx, check)
						Expect(err).NotTo(HaveOccurred())
						Expect(result.Status).To(Equal(want))
					}
				})
			}
			wg.Wait()
		})
	})

	Describe("other nodes that aren't ready", func() {
		DescribeTable("holds the message back and lets the time run", func(ctx SpecContext, other *corev1.Node) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0), other}
			expectHealthy(ctx)
			after(deadline)
			expectHealthy(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectBroken(ctx, "Node a ")
		},
			Entry("in the same pool", node("other", 4, notReady)),
			Entry("in a pool without GPUs", cpuNode("other", notReady)),
			Entry("without a pool", cpuNode("other", notReady, func(n *corev1.Node) { delete(n.Labels, "worker.gardener.cloud/pool") })),
			Entry("with an unknown state", cpuNode("other", func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionUnknown })),
			Entry("that isn't kept on purpose anymore", cpuNode("other", notReady, withCondition("Preserved", corev1.ConditionFalse))),
			Entry("without any condition", cpuNode("other", func(n *corev1.Node) { n.Status.Conditions = nil })),
		)

		It("lets the time run while the broken node itself isn't ready", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			shoot.nodes = []*corev1.Node{node("a", 0, notReady)}
			expectHealthy(ctx)
			after(deadline)
			expectHealthy(ctx)

			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectBroken(ctx)
		})

		// Gardener only reports these if there is no other problem, so our message doesn't hide its own.
		DescribeTable("doesn't mind a failed node that Gardener keeps on purpose", func(ctx SpecContext, kept *corev1.Node) {
			shoot.nodes = []*corev1.Node{node("a", 0), kept}
			expectProgressing(ctx, "Node a ")
			after(deadline)
			Expect(expectBroken(ctx, "Node a ")).NotTo(ContainSubstring("kept"))

			By("not judging its GPUs, either")
			shoot.nodes = []*corev1.Node{kept}
			expectHealthy(ctx)
		},
			Entry("in the same pool", node("kept", 0, notReady, withCondition("Preserved", corev1.ConditionTrue))),
			Entry("in a pool without GPUs", cpuNode("kept", notReady, withCondition("Preserved", corev1.ConditionTrue))),
		)

		It("reports the broken node if all others are ready", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0), node("b", 4), cpuNode("cpu")}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
		})
	})

	Describe("which nodes it judges", func() {
		DescribeTable("skips", func(ctx SpecContext, change func(*corev1.Node)) {
			shoot.nodes = []*corev1.Node{node("a", 0, change)}
			expectHealthy(ctx)
			after(deadline)
			expectHealthy(ctx)
		},
			Entry("a node that is being deleted", func(n *corev1.Node) {
				n.DeletionTimestamp = ptr.To(metav1.Now())
				n.Finalizers = []string{"node.machine.sapcloud.io/machine-controller"}
			}),
			Entry("a node whose machine is being deleted", withCondition("Terminating", corev1.ConditionTrue)),
			Entry("a node whose own machine type has no GPU", withMachineType("no-gpu")),
			Entry("a node whose own machine type is unknown", withMachineType("not-in-the-cloudprofile")),
		)

		DescribeTable("judges", func(ctx SpecContext, change func(*corev1.Node), detail string) {
			shoot.nodes = []*corev1.Node{node("a", 0, change)}
			expectProgressing(ctx, detail)
			after(deadline)
			expectBroken(ctx, detail)
		},
			Entry("a cordoned node", func(n *corev1.Node) { n.Spec.Unschedulable = true }, "0 of 4"),
			Entry("a node that doesn't terminate", withCondition("Terminating", corev1.ConditionFalse), "0 of 4"),
			Entry("a node with another machine type than its pool", withMachineType("one-gpu"), "0 of 1"),
			Entry("a node without a machine type, by the one of its pool", func(n *corev1.Node) { delete(n.Labels, "node.kubernetes.io/instance-type") }, "0 of 4"),
			Entry("a node that lost all its GPUs", withCapacity(4), "0 of 4"),
		)

		Describe("whose own machine type is unknown", func() {
			var (
				lines   []string
				logging context.Context
				unknown = withMachineType("not-in-the-cloudprofile")
			)

			BeforeEach(func(ctx SpecContext) {
				lines = nil
				logging = logf.IntoContext(ctx, funcr.New(func(_, line string) { lines = append(lines, line) }, funcr.Options{}))
			})

			names := func(count int, nodes ...string) gomegatypes.GomegaMatcher {
				parts := []string{fmt.Sprintf(`"count"=%d`, count)}
				for _, name := range nodes {
					parts = append(parts, name+" (machine type not-in-the-cloudprofile, worker pool gpu-pool)")
				}
				return containAll(parts)
			}

			It("logs each node, but only once", func() {
				shoot.nodes = []*corev1.Node{node("a", 0, unknown), node("b", 4)}
				for range 3 {
					expectHealthy(logging)
					after(30 * time.Second)
				}
				Expect(lines).To(ConsistOf(names(1, "a")))

				shoot.nodes = append(shoot.nodes, node("c", 0, unknown))
				expectHealthy(logging)
				Expect(lines).To(ConsistOf(names(1, "a"), And(names(1, "c"), Not(ContainSubstring("a (machine")))))
			})

			// The user of the shoot can create as many Node objects as they like.
			It("writes one line for many nodes and names 5 of them", func() {
				shoot.nodes = nodes(50)
				for _, n := range shoot.nodes {
					unknown(n)
				}
				expectHealthy(logging)
				Expect(lines).To(ConsistOf(names(50)))
				Expect(strings.Count(lines[0], "worker pool gpu-pool")).To(Equal(5))
			})
		})

		It("accepts a node that offers all GPUs of its own machine type", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 1, withMachineType("one-gpu"))}
			expectHealthy(ctx)
		})
	})

	Describe("likely reason", func() {
		reason := func(ctx context.Context, details ...string) {
			GinkgoHelper()
			shoot.nodes = []*corev1.Node{node("a", 0), node("b", 4)}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx, details...)
		}

		DescribeTable("names an image that can't be pulled", func(ctx SpecContext, waitingFor string) {
			shoot.pods = []*corev1.Pod{driverPod("a", func(p *corev1.Pod) {
				p.Status.ContainerStatuses = []corev1.ContainerStatus{waiting("nvidia-driver-ctr", "example.org/driver:580-1.2.3", waitingFor)}
			})}
			reason(ctx, "example.org/driver:580-1.2.3", "can't be pulled")
		},
			Entry("after several attempts", "ImagePullBackOff"),
			Entry("after the first attempt", "ErrImagePull"),
		)

		It("names an init container that fails", func(ctx SpecContext) {
			shoot.pods = []*corev1.Pod{driverPod("a", func(p *corev1.Pod) {
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{waiting("k8s-driver-manager", "example.org/manager", "CrashLoopBackOff")}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{waiting("nvidia-driver-ctr", "example.org/driver", "PodInitializing")}
			})}
			reason(ctx, "k8s-driver-manager", "CrashLoopBackOff")
		})

		DescribeTable("names an init container that hasn't finished", func(ctx SpecContext, state corev1.ContainerState) {
			shoot.pods = []*corev1.Pod{driverPod("a", func(p *corev1.Pod) {
				p.Status.Conditions = nil
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{
					{Name: "first", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
					{Name: "k8s-driver-manager", State: state},
					waiting("last", "example.org/last", "PodInitializing"),
				}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{waiting("nvidia-driver-ctr", "example.org/driver", "PodInitializing")}
			})}
			reason(ctx, "The init container k8s-driver-manager of its driver pod hasn't finished.")
		},
			// It waits without a limit until the GPU pods have left the node.
			Entry("because it still runs", corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}),
			Entry("because it has failed and starts again", corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}),
		)

		It("doesn't blame a container that only waits for the init containers", func(ctx SpecContext) {
			shoot.pods = []*corev1.Pod{driverPod("a", func(p *corev1.Pod) {
				p.Status.Conditions = nil
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{
					{Name: "k8s-driver-manager", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}},
				}
				p.Status.ContainerStatuses = []corev1.ContainerStatus{waiting("nvidia-driver-ctr", "example.org/driver", "PodInitializing")}
			})}
			reason(ctx, "Its driver pod gpu-operator/driver-a isn't ready.")
		})

		DescribeTable("says that the driver pod can't be scheduled", func(ctx SpecContext, expected string, conditions ...corev1.PodCondition) {
			shoot.pods = []*corev1.Pod{driverPod("a", unscheduled(conditions...))}
			reason(ctx, "Its driver pod gpu-operator/driver-a can't be scheduled"+expected)
		},
			Entry("with the scheduler's reason", ": 0/2 nodes are available: 1 Insufficient memory.",
				corev1.PodCondition{Type: "Other", Status: corev1.ConditionFalse, Message: "another condition"},
				corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: "0/2 nodes are available: 1 Insufficient memory."},
			),
			Entry("without a reason", "."),
			Entry("with a condition that has no message", ".", corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse}),
		)

		// The user of the shoot can write this text, and it ends up in the Shoot.
		It("shortens a long text of the scheduler", func(ctx SpecContext) {
			shoot.pods = []*corev1.Pod{driverPod("a", unscheduled(corev1.PodCondition{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: "0/2 nodes are available: " + strings.Repeat("x", 10_000),
			}))}
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			Expect(len(expectBroken(ctx, "can't be scheduled: 0/2 nodes are available: xx", "x…"))).To(BeNumerically("<", 1000))
		})

		It("says that the driver isn't loaded yet", func(ctx SpecContext) {
			shoot.pods = []*corev1.Pod{driverPod("a", func(p *corev1.Pod) {
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
			})}
			reason(ctx, "driver-a", "isn't ready")
		})

		It("doesn't blame a driver that runs", func(ctx SpecContext) {
			shoot.pods = []*corev1.Pod{driverPod("a")}
			reason(ctx, "driver runs")
		})

		DescribeTable("names both possible causes if the node has no driver pod", func(ctx SpecContext, pods ...*corev1.Pod) {
			shoot.pods = pods
			reason(ctx, "It has no driver pod. Either the GPU Operator isn't installed, see the condition SystemComponentsHealthy, or it hasn't recognised the node as a GPU node.")
		},
			Entry("no pod at all"),
			Entry("one on another node", driverPod("b")),
			Entry("one that waits for another node", driverPod("b", unscheduled())),
			Entry("one that waits for no node in particular", driverPod("a", unscheduled(), func(p *corev1.Pod) { p.Spec.Affinity = nil })),
			Entry("one in another namespace", driverPod("a", func(p *corev1.Pod) { p.Namespace = "default" })),
			Entry("another pod of the operator", driverPod("a", func(p *corev1.Pod) { p.Labels["app.kubernetes.io/component"] = "nvidia-dcgm-exporter" })),
		)
	})

	Describe("several broken nodes", func() {
		It("names up to 5 nodes, always in the same order", func(ctx SpecContext) {
			shoot.nodes = nodes(5)
			expectProgressing(ctx, "node-1", "node-5")
			after(deadline)
			detail := expectBroken(ctx, "node-1", "node-2", "node-3", "node-4", "node-5")

			shoot.reverse = true
			Expect(expectBroken(ctx)).To(Equal(detail))
		})

		It("names 5 nodes and the total if there are more", func(ctx SpecContext) {
			shoot.nodes = nodes(7)
			expectProgressing(ctx, "node-1", "node-5", "7 nodes")
			after(deadline)
			Expect(expectBroken(ctx, "node-1", "node-5", "7 nodes")).NotTo(Or(ContainSubstring("node-6"), ContainSubstring("node-7")))
		})

		It("doesn't blame a node that still has time", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("old", 0)}
			expectProgressing(ctx)
			after(deadline)
			shoot.nodes = append(shoot.nodes, node("new", 0))
			Expect(expectBroken(ctx, "old")).NotTo(ContainSubstring("new"))
		})
	})

	Describe("other installations", func() {
		foreignPolicy := shootObject("ClusterPolicy", "", "theirs")

		It("doesn't judge the nodes of another installation, and starts the time when it is gone", func(ctx SpecContext) {
			shoot.installed = false
			shoot.others = []client.Object{foreignPolicy}
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectHealthy(ctx)
			after(deadline)
			expectHealthy(ctx)

			shoot.others = nil
			shoot.installed = true
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
		})

		It("judges them if ours is installed, too", func(ctx SpecContext) {
			shoot.others = []client.Object{foreignPolicy}
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
		})

		It("judges them if nothing is installed", func(ctx SpecContext) {
			shoot.installed = false
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			expectBroken(ctx)
		})
	})

	Describe("errors", func() {
		DescribeTable("returns the error, and the time goes on", func(ctx SpecContext, request string, setUp func()) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			setUp()
			expectProgressing(ctx)

			after(14 * time.Minute)
			shoot.failing = request
			expectError(ctx)
			after(time.Minute)
			expectError(ctx)

			shoot.failing = ""
			expectBroken(ctx)
		},
			Entry("Cluster", "get Cluster", func() {}),
			Entry("nodes of GPU pools", "list NodeList worker.gardener.cloud/pool in (gpu-pool)", func() {}),
			Entry("other nodes", "list NodeList worker.gardener.cloud/pool notin (gpu-pool)", func() {}),
			Entry("ManagedResource", "get ManagedResource", func() {}),
			Entry("other installations", "list ClusterPolicyList", func() { shoot.installed = false }),
		)

		It("returns the error if it can't list the driver pods", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			expectProgressing(ctx)
			after(deadline)
			shoot.failing = "list PodList app.kubernetes.io/component=nvidia-driver"
			expectError(ctx)
			shoot.failing = ""
			expectBroken(ctx)
		})

		It("starts the time even if a later request fails", func(ctx SpecContext) {
			shoot.nodes = []*corev1.Node{node("a", 0)}
			shoot.failing = "get ManagedResource"
			expectError(ctx)
			after(deadline)
			shoot.failing = ""
			expectBroken(ctx)
		})

		It("returns an error if the Cluster has no CloudProfile", func(ctx SpecContext) {
			shoot.machineTypes = nil
			result, err := shoot.run(ctx, check)
			Expect(err).To(MatchError(ContainSubstring("CloudProfile")))
			Expect(result).To(BeNil())
		})
	})
})

// testShoot is a shoot with its control plane. Tests change it between two runs of the check.
type testShoot struct {
	namespace    string
	workers      []gardencorev1beta1.Worker
	machineTypes []gardencorev1beta1.MachineType
	// isHibernated is true from the end of the hibernation until the end of the wake-up.
	isHibernated bool
	// installed tells whether our ManagedResource exists.
	installed bool
	// installation is the UID of our ManagedResource.
	installation types.UID
	// applied is the condition ResourcesApplied of our ManagedResource. It is empty until the resource manager sets it.
	applied gardencorev1beta1.Condition
	nodes   []*corev1.Node
	pods    []*corev1.Pod
	others  []client.Object
	// withoutCRDs makes the shoot answer as if it never had a GPU Operator.
	withoutCRDs bool
	// failing is the request that fails, written as in requests.
	failing string
	// reverse turns the order of the nodes around, as a client with a cache returns them in any order.
	reverse bool

	// requests are the requests to the shoot in the last run.
	requests []string
}

func newShoot(namespace string) *testShoot {
	return &testShoot{
		namespace: namespace,
		workers:   []gardencorev1beta1.Worker{cpuPool, supportedPool},
		machineTypes: []gardencorev1beta1.MachineType{
			{Name: "no-gpu", GPU: resource.MustParse("0")},
			{Name: "one-gpu", GPU: resource.MustParse("1")},
			{Name: "four-gpus", GPU: resource.MustParse("4")},
		},
		installed: true,
	}
}

// run does what the library does: it copies the registered check, gives the copy its clients and runs it.
func (s *testShoot) run(ctx context.Context, registered extensionshealthcheck.HealthCheck) (*extensionshealthcheck.SingleCheckResult, error) {
	GinkgoHelper()
	original := reflect.ValueOf(registered)
	copied := reflect.New(original.Elem().Type())
	copied.Elem().Set(original.Elem())
	check := copied.Interface().(extensionshealthcheck.HealthCheck)

	Expect(extensionshealthcheck.SourceClientInfo(s.seedClient(), check)).To(BeTrue())
	Expect(extensionshealthcheck.TargetClientInfo(s.shootClient(), check)).To(BeTrue())
	check.SetLoggerSuffix("gpu-nvidia", "Extension")
	return check.Check(ctx, types.NamespacedName{Namespace: s.namespace, Name: "gpu-nvidia"})
}

func (s *testShoot) seedClient() client.Client {
	GinkgoHelper()
	cluster := &extensionsv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: s.namespace}}
	cluster.Spec.Shoot = raw(&gardencorev1beta1.Shoot{
		TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "Shoot"},
		Spec:     gardencorev1beta1.ShootSpec{Provider: gardencorev1beta1.Provider{Workers: s.workers}},
		Status:   gardencorev1beta1.ShootStatus{IsHibernated: s.isHibernated},
	})
	if s.machineTypes != nil {
		cluster.Spec.CloudProfile = raw(&gardencorev1beta1.CloudProfile{
			TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "CloudProfile"},
			Spec:     gardencorev1beta1.CloudProfileSpec{MachineTypes: s.machineTypes},
		})
	}
	objects := []client.Object{cluster}
	if s.installed {
		managedResource := &resourcesv1alpha1.ManagedResource{ObjectMeta: metav1.ObjectMeta{Namespace: s.namespace, Name: "extension-gpu-nvidia", UID: s.installation}}
		if s.applied.Status != "" {
			s.applied.Type = resourcesv1alpha1.ResourcesApplied
			managedResource.Status.Conditions = []gardencorev1beta1.Condition{
				{Type: resourcesv1alpha1.ResourcesHealthy, Status: gardencorev1beta1.ConditionFalse, Reason: "Other", Message: "another condition"},
				s.applied,
			}
		}
		objects = append(objects, managedResource)
	}

	return fake.NewClientBuilder().
		WithScheme(extensionscontroller.ExtensionsScheme).
		WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
				if s.failing == "get "+reflect.TypeOf(object).Elem().Name() {
					return errServer
				}
				return c.Get(ctx, key, object, opts...)
			},
		}).
		Build()
}

func (s *testShoot) shootClient() client.Client {
	GinkgoHelper()
	s.requests = nil
	scheme := runtime.NewScheme()
	Expect(corev1.AddToScheme(scheme)).To(Succeed())
	Expect(appsv1.AddToScheme(scheme)).To(Succeed())
	// Otherwise the fake client can only list these kinds if it holds nothing but their metadata.
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "nvidia.com", Version: "v1", Kind: "ClusterPolicyList"}, &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(schema.GroupVersionKind{Group: "nvidia.com", Version: "v1alpha1", Kind: "GPUClusterList"}, &unstructured.UnstructuredList{})

	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(s.others...)
	for _, n := range s.nodes {
		builder.WithObjects(n.DeepCopy())
	}
	for _, p := range s.pods {
		builder.WithObjects(p.DeepCopy())
	}
	answer := func(kind, request string) error {
		s.requests = append(s.requests, request)
		if s.failing == request {
			return errServer
		}
		if s.withoutCRDs && slices.Contains([]string{"ClusterPolicy", "ClusterPolicyList", "GPUClusterList"}, kind) {
			version := schema.GroupVersion{Group: "nvidia.com", Version: "v1"}
			return &apiutil.ErrResourceDiscoveryFailed{version: &meta.NoResourceMatchError{PartialResource: version.WithResource("")}}
		}
		return nil
	}
	return builder.WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
			kind := object.GetObjectKind().GroupVersionKind().Kind
			if err := answer(kind, "get "+kind+" "+key.Name); err != nil {
				return err
			}
			return c.Get(ctx, key, object, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			kind := reflect.TypeOf(list).Elem().Name()
			if metadata, ok := list.(*metav1.PartialObjectMetadataList); ok {
				kind = metadata.Kind
			}
			request := "list " + kind
			if options := (&client.ListOptions{}).ApplyOptions(opts); options.LabelSelector != nil {
				request += " " + options.LabelSelector.String()
			}
			if err := answer(kind, request); err != nil {
				return err
			}

			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			// An API server returns only the first objects, but the fake client ignores the limit.
			if metadata, ok := list.(*metav1.PartialObjectMetadataList); ok {
				if options := (&client.ListOptions{}).ApplyOptions(opts); options.Limit > 0 {
					metadata.Items = metadata.Items[:min(int64(len(metadata.Items)), options.Limit)]
				}
			}
			if nodes, ok := list.(*corev1.NodeList); ok && s.reverse {
				slices.Reverse(nodes.Items)
			}
			return nil
		},
	}).Build()
}

func pool(name, machineType, image string) gardencorev1beta1.Worker {
	return gardencorev1beta1.Worker{
		Name: name,
		Machine: gardencorev1beta1.Machine{
			Type:         machineType,
			Image:        &gardencorev1beta1.ShootMachineImage{Name: image, Version: ptr.To(osversions.Supported()[0])},
			Architecture: ptr.To("amd64"),
		},
	}
}

// node returns a ready node of the supported pool that offers this number of GPUs.
func node(name string, offered int64, changes ...func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			UID:  types.UID("uid-of-" + name),
			Labels: map[string]string{
				"worker.gardener.cloud/pool":       "gpu-pool",
				"node.kubernetes.io/instance-type": "four-gpus",
			},
		},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8")},
			Capacity:    corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8")},
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	// A node that never offered a GPU doesn't have the resource at all.
	if offered > 0 {
		n.Status.Allocatable[gpus] = *resource.NewQuantity(offered, resource.DecimalSI)
		n.Status.Capacity[gpus] = *resource.NewQuantity(offered, resource.DecimalSI)
	}
	for _, change := range changes {
		change(n)
	}
	return n
}

func cpuNode(name string, changes ...func(*corev1.Node)) *corev1.Node {
	return node(name, 0, append([]func(*corev1.Node){inPool("cpu-pool"), withMachineType("no-gpu")}, changes...)...)
}

// nodes returns this number of nodes without GPUs, named node-1, node-2 and so on.
func nodes(count int) []*corev1.Node {
	var result []*corev1.Node
	for i := range count {
		result = append(result, node(fmt.Sprintf("node-%d", i+1), 0))
	}
	return result
}

func notReady(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionFalse }

func inPool(name string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Labels["worker.gardener.cloud/pool"] = name }
}

func withMachineType(name string) func(*corev1.Node) {
	return func(n *corev1.Node) { n.Labels["node.kubernetes.io/instance-type"] = name }
}

func withCapacity(count int64) func(*corev1.Node) {
	return func(n *corev1.Node) {
		n.Status.Capacity[gpus] = *resource.NewQuantity(count, resource.DecimalSI)
		if _, ok := n.Status.Allocatable[gpus]; !ok {
			n.Status.Allocatable[gpus] = resource.MustParse("0")
		}
	}
}

func withCondition(conditionType corev1.NodeConditionType, status corev1.ConditionStatus) func(*corev1.Node) {
	return func(n *corev1.Node) {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: conditionType, Status: status})
	}
}

// driverPod returns a driver pod on the node that is ready.
func driverPod(nodeName string, changes ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "gpu-operator",
			Name:      "driver-" + nodeName,
			Labels:    map[string]string{"app.kubernetes.io/component": "nvidia-driver"},
		},
		Spec: corev1.PodSpec{NodeName: nodeName},
		Status: corev1.PodStatus{
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "nvidia-driver-ctr", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
	for _, change := range changes {
		change(p)
	}
	return p
}

// unscheduled takes the pod off its node. As the DaemonSet controller does, it leaves the node in the affinity.
func unscheduled(conditions ...corev1.PodCondition) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{p.Spec.NodeName}}},
			}}},
		}}
		p.Spec.NodeName = ""
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: conditions}
	}
}

func waiting(container, image, reason string) corev1.ContainerStatus {
	return corev1.ContainerStatus{
		Name:  container,
		Image: image,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
	}
}

func containAll(parts []string) gomegatypes.GomegaMatcher {
	matchers := []gomegatypes.GomegaMatcher{}
	for _, part := range parts {
		matchers = append(matchers, ContainSubstring(part))
	}
	return And(matchers...)
}

// raw returns the object as the Cluster resource holds it.
func raw(object any) runtime.RawExtension {
	GinkgoHelper()
	data, err := json.Marshal(object)
	Expect(err).NotTo(HaveOccurred())
	return runtime.RawExtension{Raw: data}
}
