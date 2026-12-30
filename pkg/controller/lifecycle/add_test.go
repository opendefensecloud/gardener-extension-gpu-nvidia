// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"context"
	"net/http"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllertest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
)

var _ = Describe("AddToManager", func() {
	It("only handles the type gpu-nvidia of the class shoot", func(ctx SpecContext) {
		extensionOf := func(name, extensionType string, class *extensionsv1alpha1.ExtensionClass) *extensionsv1alpha1.Extension {
			return &extensionsv1alpha1.Extension{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
				Spec:       extensionsv1alpha1.ExtensionSpec{DefaultSpec: extensionsv1alpha1.DefaultSpec{Type: extensionType, Class: class}},
			}
		}
		// Ours comes last, so the others are done when it is.
		extensions := []*extensionsv1alpha1.Extension{
			extensionOf("another-type", "registry-cache", nil),
			extensionOf("class-seed", "gpu-nvidia", ptr.To(extensionsv1alpha1.ExtensionClassSeed)),
			extensionOf("class-garden", "gpu-nvidia", ptr.To(extensionsv1alpha1.ExtensionClassGarden)),
			extensionOf("ours", "gpu-nvidia", nil),
		}

		objects := []client.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace, Labels: map[string]string{"gardener.cloud/role": "shoot"}}},
			&extensionsv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: namespace},
				Spec: extensionsv1alpha1.ClusterSpec{Shoot: raw(&gardencorev1beta1.Shoot{
					TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "Shoot"},
					// Hibernation is the shortest way to a successful reconcile.
					Spec: gardencorev1beta1.ShootSpec{Hibernation: &gardencorev1beta1.Hibernation{Enabled: ptr.To(true)}},
				})},
			},
		}
		informer := &fullInformer{FakeInformer: controllertest.NewFakeInformer(controllertest.Synced)}
		for _, ex := range extensions {
			objects = append(objects, ex)
			informer.objects = append(informer.objects, ex.DeepCopy())
		}
		scheme := extensionscontroller.ExtensionsScheme
		seed := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithStatusSubresource(&extensionsv1alpha1.Extension{}).Build()

		// Nothing here talks to an API server.
		mgr, err := manager.New(&rest.Config{}, manager.Options{
			Scheme:         scheme,
			Metrics:        metricsserver.Options{BindAddress: "0"},
			MapperProvider: func(*rest.Config, *http.Client) (meta.RESTMapper, error) { return seed.RESTMapper(), nil },
			NewClient:      func(*rest.Config, client.Options) (client.Client, error) { return seed, nil },
			NewCache: func(*rest.Config, cache.Options) (cache.Cache, error) {
				return &informertest.FakeInformers{
					Scheme: scheme,
					InformersByGVK: map[schema.GroupVersionKind]toolscache.SharedIndexInformer{
						extensionsv1alpha1.SchemeGroupVersion.WithKind("Extension"): informer,
					},
				}, nil
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(lifecycle.AddToManager(ctx, mgr)).To(Succeed())

		running, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(running) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).Should(Receive(BeNil()))
		})

		get := func(ex *extensionsv1alpha1.Extension) *extensionsv1alpha1.Extension {
			GinkgoHelper()
			current := &extensionsv1alpha1.Extension{}
			Expect(seed.Get(ctx, client.ObjectKeyFromObject(ex), current)).To(Succeed())
			return current
		}
		ours, others := extensions[3], extensions[:3]
		Eventually(func() *gardencorev1beta1.LastOperation { return get(ours).Status.LastOperation }).Should(
			HaveValue(HaveField("State", gardencorev1beta1.LastOperationStateSucceeded)))
		Expect(get(ours).Finalizers).To(ConsistOf("extensions.gardener.cloud/gpu-nvidia"))
		for _, ex := range others {
			Consistently(func() []string { return get(ex).Finalizers }, "50ms").Should(BeEmpty(), ex.Name)
			Expect(get(ex).Status.LastOperation).To(BeNil(), ex.Name)
		}
	})
})

// fullInformer reports its objects as soon as somebody watches them.
type fullInformer struct {
	*controllertest.FakeInformer
	objects []client.Object
}

func (i *fullInformer) AddEventHandlerWithOptions(handler toolscache.ResourceEventHandler, options toolscache.HandlerOptions) (toolscache.ResourceEventHandlerRegistration, error) {
	registration, err := i.FakeInformer.AddEventHandlerWithOptions(handler, options)
	for _, object := range i.objects {
		handler.OnAdd(object, true)
	}
	return registration, err
}
