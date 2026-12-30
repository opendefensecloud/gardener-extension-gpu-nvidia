// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package webhook_test

import (
	"context"
	"encoding/json"

	extensionswebhook "github.com/gardener/gardener/extensions/pkg/webhook"
	"github.com/gardener/gardener/pkg/utils/test"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/webhook"
)

var _ = Describe("New", func() {
	var wh *extensionswebhook.Webhook

	BeforeEach(func() {
		scheme := runtime.NewScheme()
		Expect(appsv1.AddToScheme(scheme)).To(Succeed())

		var err error
		wh, err = webhook.New(test.FakeManager{
			Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
			Scheme: scheme,
		})
		Expect(err).NotTo(HaveOccurred())
	})

	It("only gets Deployments of the resource manager in control planes of shoots with the extension", func() {
		Expect(wh.Name).To(Equal("resource-manager"))
		Expect(wh.Action).To(Equal("mutating"))
		Expect(wh.Target).To(Equal("seed"))
		Expect(wh.Types).To(Equal([]extensionswebhook.Type{{Obj: &appsv1.Deployment{}}}))
		Expect(wh.NamespaceSelector).To(Equal(&metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{
				Key:      "extensions.gardener.cloud/gpu-nvidia",
				Operator: metav1.LabelSelectorOpIn,
				Values:   []string{"true"},
			}},
		}))
		Expect(wh.ObjectSelector).To(Equal(&metav1.LabelSelector{
			MatchLabels: map[string]string{"app": "gardener-resource-manager"},
		}))
	})

	Describe("the handler", func() {
		handle := func(d *appsv1.Deployment) admission.Response {
			raw, err := json.Marshal(d)
			Expect(err).NotTo(HaveOccurred())
			return wh.Webhook.Handler.Handle(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Kind:      metav1.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"},
				Object:    runtime.RawExtension{Raw: raw},
			}})
		}

		It("adds the argument to the resource manager", func() {
			response := handle(deployment("gardener-resource-manager", container("gardener-resource-manager", "--config=x")))
			Expect(response.Allowed).To(BeTrue())
			Expect(json.Marshal(response.Patches)).To(MatchJSON(`[{
				"op": "add",
				"path": "/spec/template/spec/containers/0/args/1",
				"value": "--extra-target-namespace=gpu-operator"
			}]`))
		})

		It("doesn't change another Deployment with the same label", func() {
			response := handle(deployment("another", container("gardener-resource-manager", "--config=x")))
			Expect(response.Allowed).To(BeTrue())
			Expect(response.Patches).To(BeEmpty())
			Expect(response.Patch).To(BeEmpty())
		})

		It("refuses a resource manager without the expected container", func() {
			response := handle(deployment("gardener-resource-manager", container("sidecar")))
			Expect(response.Allowed).To(BeFalse())
		})
	})
})
