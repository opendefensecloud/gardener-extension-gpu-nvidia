// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package gpupool_test

import (
	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpupool"
)

// clusterWith returns a Cluster with these worker pools and with machine types that have 0, 1 and 4 GPUs.
func clusterWith(workers ...gardencorev1beta1.Worker) *extensionscontroller.Cluster {
	return &extensionscontroller.Cluster{
		CloudProfile: &gardencorev1beta1.CloudProfile{
			Spec: gardencorev1beta1.CloudProfileSpec{
				MachineTypes: []gardencorev1beta1.MachineType{
					{Name: "no-gpu", GPU: resource.MustParse("0")},
					{Name: "one-gpu", GPU: resource.MustParse("1")},
					{Name: "four-gpus", GPU: resource.MustParse("4")},
				},
			},
		},
		Shoot: &gardencorev1beta1.Shoot{
			Spec: gardencorev1beta1.ShootSpec{
				Provider: gardencorev1beta1.Provider{Workers: workers},
			},
		},
	}
}

// worker returns a pool with two nodes that run Garden Linux 2150.19.0 on amd64, changed by the mutators.
func worker(machineType string, mutators ...func(*gardencorev1beta1.Worker)) gardencorev1beta1.Worker {
	w := gardencorev1beta1.Worker{
		Name:    "pool",
		Minimum: 2,
		Maximum: 2,
		Machine: gardencorev1beta1.Machine{
			Type:         machineType,
			Image:        &gardencorev1beta1.ShootMachineImage{Name: "gardenlinux", Version: ptr.To("2150.19.0")},
			Architecture: ptr.To("amd64"),
		},
	}
	for _, mutate := range mutators {
		mutate(&w)
	}
	return w
}

// pool returns what Detect reports for worker("one-gpu"), changed by the mutators.
func pool(mutators ...func(*gpupool.Pool)) gpupool.Pool {
	p := gpupool.Pool{
		Name:         "pool",
		MachineType:  "one-gpu",
		Image:        "gardenlinux",
		ImageVersion: "2150.19.0",
		Architecture: "amd64",
		GPUs:         1,
	}
	for _, mutate := range mutators {
		mutate(&p)
	}
	return p
}

var _ = Describe("Detect", func() {
	DescribeTable("sorts a worker pool",
		func(w gardencorev1beta1.Worker, expected gpupool.Result) {
			Expect(gpupool.Detect(clusterWith(w))).To(Equal(expected))
		},
		Entry("no GPU",
			worker("no-gpu"),
			gpupool.Result{},
		),
		Entry("four GPUs",
			worker("four-gpus"),
			gpupool.Result{Supported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.MachineType, p.GPUs = "four-gpus", 4 })}},
		),
		Entry("an OS version that isn't listed",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Image.Version = ptr.To("2150.99.0") }),
			gpupool.Result{Supported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.ImageVersion = "2150.99.0" })}},
		),
		Entry("no OS version",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Image.Version = nil }),
			gpupool.Result{Supported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.ImageVersion = "" })}},
		),
		Entry("ubuntu",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Image.Name = "ubuntu" }),
			gpupool.Result{Unsupported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.Image = "ubuntu" })}},
		),
		Entry("gardenlinux-fips",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Image.Name = "gardenlinux-fips" }),
			gpupool.Result{Unsupported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.Image = "gardenlinux-fips" })}},
		),
		Entry("arm64",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Architecture = ptr.To("arm64") }),
			gpupool.Result{Unsupported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.Architecture = "arm64" })}},
		),
		Entry("no architecture, which means amd64",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Architecture = nil }),
			gpupool.Result{Supported: []gpupool.Pool{pool()}},
		),
		Entry("no machine image",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Machine.Image = nil }),
			gpupool.Result{Unsupported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.Image, p.ImageVersion = "", "" })}},
		),
		Entry("a machine type that the CloudProfile doesn't have",
			worker("gone"),
			gpupool.Result{Unknown: []string{"pool"}},
		),
		Entry("minimum 0",
			worker("one-gpu", func(w *gardencorev1beta1.Worker) { w.Minimum = 0 }),
			gpupool.Result{Supported: []gpupool.Pool{pool()}},
		),
	)

	It("sorts every pool of a shoot", func() {
		named := func(name string) func(*gardencorev1beta1.Worker) {
			return func(w *gardencorev1beta1.Worker) { w.Name = name }
		}
		ubuntu := func(w *gardencorev1beta1.Worker) { w.Machine.Image.Name = "ubuntu" }

		Expect(gpupool.Detect(clusterWith(
			worker("no-gpu", named("cpu")),
			worker("one-gpu", named("a")),
			worker("one-gpu", named("b"), ubuntu),
			worker("gone", named("c")),
			worker("one-gpu", named("d")),
		))).To(Equal(gpupool.Result{
			Supported: []gpupool.Pool{
				pool(func(p *gpupool.Pool) { p.Name = "a" }),
				pool(func(p *gpupool.Pool) { p.Name = "d" }),
			},
			Unsupported: []gpupool.Pool{pool(func(p *gpupool.Pool) { p.Name, p.Image = "b", "ubuntu" })},
			Unknown:     []string{"c"},
		}))
	})

	It("finds nothing in a shoot without workers", func() {
		Expect(gpupool.Detect(clusterWith())).To(Equal(gpupool.Result{}))
	})

	DescribeTable("fails if the Cluster is incomplete",
		func(mutate func(*extensionscontroller.Cluster) *extensionscontroller.Cluster, message string) {
			result, err := gpupool.Detect(mutate(clusterWith(worker("one-gpu"))))
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(result).To(Equal(gpupool.Result{}))
		},
		Entry("no Cluster",
			func(*extensionscontroller.Cluster) *extensionscontroller.Cluster { return nil }, "Shoot"),
		Entry("no Shoot",
			func(c *extensionscontroller.Cluster) *extensionscontroller.Cluster { c.Shoot = nil; return c }, "Shoot"),
		Entry("no CloudProfile",
			func(c *extensionscontroller.Cluster) *extensionscontroller.Cluster { c.CloudProfile = nil; return c }, "CloudProfile"),
	)
})

var _ = Describe("MachineTypeGPUs", func() {
	DescribeTable("returns the number of GPUs",
		func(machineType string, expectedCount int64, expectedKnown bool) {
			count, known := gpupool.MachineTypeGPUs(clusterWith(), machineType)
			Expect(count).To(Equal(expectedCount))
			Expect(known).To(Equal(expectedKnown))
		},
		Entry("four GPUs", "four-gpus", int64(4), true),
		Entry("no GPU", "no-gpu", int64(0), true),
		Entry("a machine type that the CloudProfile doesn't have", "gone", int64(0), false),
	)

	It("knows no machine type without a CloudProfile", func() {
		for _, cluster := range []*extensionscontroller.Cluster{nil, {}} {
			count, known := gpupool.MachineTypeGPUs(cluster, "one-gpu")
			Expect(count).To(BeZero())
			Expect(known).To(BeFalse())
		}
	})
})
