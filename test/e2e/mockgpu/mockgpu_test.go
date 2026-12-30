// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

// Package mockgpu_test installs the GPU Operator with our settings on a kind cluster whose node has mock GPUs. It shows
// what the other tests can't: that a node offers its GPUs in the end. But it needs a few settings that shoots don't
// have, because there is no driver to install.
//
// Don't start this test directly. run.sh creates the cluster for it.
package mockgpu_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
)

func TestMockGPU(t *testing.T) {
	if os.Getenv("CI") != "true" {
		t.Fatal(`This test needs the cluster of run.sh and only runs in CI, where the environment variable CI is "true".`)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Mock GPU Suite")
}

var _ = It("lets the node offer its GPUs", func(ctx SpecContext) {
	kubeconfig := os.Getenv("E2E_KUBECONFIG")
	// Only the file from run.sh, never a default one.
	Expect(kubeconfig).NotTo(BeEmpty(), "run.sh must set E2E_KUBECONFIG")
	restConfig, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	Expect(err).NotTo(HaveOccurred())
	shoot, err := client.New(restConfig, client.Options{})
	Expect(err).NotTo(HaveOccurred())
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	Expect(err).NotTo(HaveOccurred())
	version, err := discoveryClient.ServerVersion()
	Expect(err).NotTo(HaveOccurred())

	objects, err := gpuoperator.Objects(gpuoperator.Config{
		KubernetesVersion: strings.TrimPrefix(version.GitVersion, "v"),
		ExtraValues:       mockValues(),
	})
	Expect(err).NotTo(HaveOccurred())
	for _, object := range objects {
		// The API server needs a moment until it accepts the objects of a new CRD.
		Eventually(ctx, func(ctx context.Context) error {
			return shoot.Create(ctx, object.DeepCopy())
		}).WithTimeout(time.Minute).WithPolling(time.Second).Should(Succeed(), "%s %s", object.GetKind(), object.GetName())
	}

	Eventually(ctx, func(ctx context.Context) (map[string]int64, error) {
		nodes := &corev1.NodeList{}
		if err := shoot.List(ctx, nodes); err != nil {
			return nil, err
		}
		gpus := map[string]int64{}
		for _, node := range nodes.Items {
			gpus[node.Name] = node.Status.Allocatable.Name("nvidia.com/gpu", "").Value()
		}
		return gpus, nil
	}).WithTimeout(10*time.Minute).WithPolling(5*time.Second).Should(HaveEach(BeNumerically(">", 0)), "GPUs by node")
})

// mockValues returns the chart values for the mock GPUs.
func mockValues() map[string]any {
	GinkgoHelper()
	data, err := os.ReadFile("values.yaml")
	Expect(err).NotTo(HaveOccurred())
	values := map[string]any{}
	Expect(yaml.UnmarshalStrict(data, &values)).To(Succeed())
	return values
}
