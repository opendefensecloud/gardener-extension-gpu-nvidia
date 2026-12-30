// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package webhook_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/webhook"
)

const ourArgument = "--extra-target-namespace=gpu-operator"

// deployment returns a Deployment as gardenlet creates it for the resource manager, but with these containers.
func deployment(name string, containers ...corev1.Container) *appsv1.Deployment {
	return &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "shoot--a--b",
			Name:      name,
			Labels:    map[string]string{"app": "gardener-resource-manager"},
		},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: containers}},
		},
	}
}

func container(name string, args ...string) corev1.Container {
	return corev1.Container{Name: name, Args: args}
}

var _ = Describe("Ensurer", func() {
	ensure := func(d *appsv1.Deployment) error {
		return webhook.NewEnsurer().EnsureGardenerResourceManagerDeployment(context.Background(), nil, d, nil)
	}

	DescribeTable("adds the argument after the existing ones",
		func(args, expected []string) {
			d := deployment("gardener-resource-manager", container("gardener-resource-manager", args...))
			Expect(ensure(d)).To(Succeed())
			Expect(d.Spec.Template.Spec.Containers[0].Args).To(Equal(expected))
		},
		Entry("to gardenlet's argument",
			[]string{"--config=x"},
			[]string{"--config=x", "--extra-target-namespace=gpu-operator"}),
		Entry("to no arguments",
			nil,
			[]string{"--extra-target-namespace=gpu-operator"}),
		Entry("and keeps the argument of another extension",
			[]string{"--config=x", "--extra-target-namespace=agent-sandbox-system"},
			[]string{"--config=x", "--extra-target-namespace=agent-sandbox-system", "--extra-target-namespace=gpu-operator"}),
		Entry("and doesn't take a namespace with the same prefix for ours",
			[]string{"--config=x", "--extra-target-namespace=gpu-operator-2"},
			[]string{"--config=x", "--extra-target-namespace=gpu-operator-2", "--extra-target-namespace=gpu-operator"}),
	)

	It("adds the argument once, wherever it is", func() {
		d := deployment("gardener-resource-manager", container("gardener-resource-manager", "--config=x"))
		Expect(ensure(d)).To(Succeed())

		// Another extension adds its argument after ours.
		args := append(d.Spec.Template.Spec.Containers[0].Args, "--extra-target-namespace=agent-sandbox-system")
		d.Spec.Template.Spec.Containers[0].Args = args
		Expect(ensure(d)).To(Succeed())
		Expect(d.Spec.Template.Spec.Containers[0].Args).To(Equal([]string{
			"--config=x", "--extra-target-namespace=gpu-operator", "--extra-target-namespace=agent-sandbox-system",
		}))
	})

	It("changes nothing but the resource manager's container", func() {
		d := deployment("gardener-resource-manager", container("sidecar", "--a"), container("gardener-resource-manager", "--config=x"))
		expected := d.DeepCopy()
		expected.Spec.Template.Spec.Containers[1].Args = []string{"--config=x", ourArgument}
		Expect(ensure(d)).To(Succeed())
		Expect(d).To(Equal(expected))
	})

	It("fails without the resource manager's container", func() {
		d := deployment("gardener-resource-manager", container("sidecar", "--a"))
		unchanged := d.DeepCopy()
		Expect(ensure(d)).To(MatchError(ContainSubstring(`"gardener-resource-manager"`)))
		Expect(d).To(Equal(unchanged))
	})
})

var _ = DescribeTable("HasArgument",
	func(d *appsv1.Deployment, expected bool) {
		Expect(webhook.HasArgument(d)).To(Equal(expected))
	},
	Entry("no Deployment", nil, false),
	Entry("no containers", deployment("gardener-resource-manager"), false),
	Entry("no arguments", deployment("gardener-resource-manager", container("gardener-resource-manager")), false),
	Entry("only a namespace with the same prefix",
		deployment("gardener-resource-manager", container("gardener-resource-manager", ourArgument+"-2")), false),
	Entry("the argument in another container",
		deployment("gardener-resource-manager", container("sidecar", ourArgument), container("gardener-resource-manager", "--config=x")), false),
	Entry("the argument between others",
		deployment("gardener-resource-manager", container("sidecar"), container("gardener-resource-manager", "--config=x", ourArgument, "--extra-target-namespace=agent-sandbox-system")), true),
)
