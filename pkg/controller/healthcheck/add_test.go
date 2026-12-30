// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllertest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

var _ = Describe("Registration", func() {
	It("uses the options, and reports each check in the condition that it belongs to", func() {
		args, checks := registration(AddOptions{
			ControllerOptions: controller.Options{MaxConcurrentReconciles: 7},
			NodeDeadline:      time.Minute,
		})
		Expect(args.Controller.MaxConcurrentReconciles).To(Equal(7))
		Expect(args.HealthCheckConfig.SyncPeriod.Duration).To(Equal(30 * time.Second))

		Expect(checks).To(HaveLen(2))
		Expect(checks[0].ConditionType).To(Equal("EveryNodeReady"))
		Expect(checks[0].HealthCheck).To(PointTo(BeAssignableToTypeOf(nodeCheck{})))
		Expect(checks[0].HealthCheck.(*nodeCheck).deadline).To(Equal(time.Minute))
		Expect(checks[1].ConditionType).To(Equal("SystemComponentsHealthy"))
		Expect(checks[1].HealthCheck).To(PointTo(BeAssignableToTypeOf(installationCheck{})))
		Expect(checks[1].HealthCheck.(*installationCheck).deadline).To(Equal(15 * time.Minute))
	})

	It("gives nodes 15 minutes by default", func() {
		Expect(DefaultAddOptions.NodeDeadline).To(Equal(15 * time.Minute))
	})

	It("only writes conditions for the type gpu-nvidia of the class shoot", func(ctx SpecContext) {
		const namespace = "shoot--a--b"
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

		// For a hibernated shoot, the library writes the conditions without asking the shoot.
		shoot, err := json.Marshal(&gardencorev1beta1.Shoot{
			TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "Shoot"},
			Spec:     gardencorev1beta1.ShootSpec{Hibernation: &gardencorev1beta1.Hibernation{Enabled: ptr.To(true)}},
		})
		Expect(err).NotTo(HaveOccurred())
		objects := []client.Object{&extensionsv1alpha1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
			Spec:       extensionsv1alpha1.ClusterSpec{Shoot: runtime.RawExtension{Raw: shoot}},
		}}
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
					// The controller watches both kinds. The fake would add a missing one without a lock.
					InformersByGVK: map[schema.GroupVersionKind]toolscache.SharedIndexInformer{
						extensionsv1alpha1.SchemeGroupVersion.WithKind("Extension"): informer,
						extensionsv1alpha1.SchemeGroupVersion.WithKind("Cluster"):   controllertest.NewFakeInformer(controllertest.Synced),
					},
				}, nil
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(AddToManager(ctx, mgr)).To(Succeed())

		running, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- mgr.Start(running) }()
		DeferCleanup(func() {
			stop()
			Eventually(done).Should(Receive(BeNil()))
		})

		conditions := func(ex *extensionsv1alpha1.Extension) []gardencorev1beta1.Condition {
			GinkgoHelper()
			current := &extensionsv1alpha1.Extension{}
			Expect(seed.Get(ctx, client.ObjectKeyFromObject(ex), current)).To(Succeed())
			return current.Status.Conditions
		}
		ours, others := extensions[3], extensions[:3]
		Eventually(conditions).WithArguments(ours).Should(ConsistOf(
			HaveField("Type", gardencorev1beta1.ShootEveryNodeReady),
			HaveField("Type", gardencorev1beta1.ShootSystemComponentsHealthy),
		))
		for _, ex := range others {
			Consistently(conditions, "50ms").WithArguments(ex).Should(BeEmpty(), ex.Name)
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
