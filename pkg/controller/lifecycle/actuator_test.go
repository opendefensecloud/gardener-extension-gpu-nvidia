// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package lifecycle_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/andybalholm/brotli"
	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	"github.com/gardener/gardener/extensions/pkg/controller/extension"
	v1beta1helper "github.com/gardener/gardener/pkg/api/core/v1beta1/helper"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/utils/managedresources"
	"github.com/gardener/gardener/pkg/utils/test"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	namespace = "shoot--a--b"
	// ourOrigin is what the resource manager wrote before a control plane migration, when the seed was another one.
	ourOrigin = "old-seed:shoot--a--b/extension-gpu-nvidia"
	// finalizer is the one that the resource manager removes when the objects in the shoot are gone.
	finalizer = "resources.gardener.cloud/gardener-resource-manager"
)

var (
	cpuPool         = pool("cpu", "no-gpu", "gardenlinux")
	supportedPool   = pool("gpu", "one-gpu", "gardenlinux")
	unsupportedPool = pool("ubuntu", "one-gpu", "ubuntu")
	unknownPool     = pool("unknown", "not-in-the-cloudprofile", "gardenlinux")
)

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

var _ = Describe("Actuator", func() {
	var (
		// Tests change these before they call start. What is nil doesn't exist.
		ex              *extensionsv1alpha1.Extension
		shoot           *gardencorev1beta1.Shoot
		cloudProfile    *gardencorev1beta1.CloudProfile
		resourceManager *appsv1.Deployment
		installed       *resourcesv1alpha1.ManagedResource
		inShoot         []client.Object
		shootClientErr  error

		// Tests read these after they called start.
		seed client.Client
		// writes are the requests to the seed that change something, for example "create Secret".
		writes       []string
		shootClients int
		// shootClientTimeout is how long the last request for a shoot client could take, or zero without a limit.
		shootClientTimeout time.Duration
	)

	BeforeEach(func() {
		ex = &extensionsv1alpha1.Extension{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "gpu-nvidia"}}
		shoot = &gardencorev1beta1.Shoot{
			TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "Shoot"},
			Spec: gardencorev1beta1.ShootSpec{
				Kubernetes: gardencorev1beta1.Kubernetes{Version: "1.36.8"},
				Provider:   gardencorev1beta1.Provider{Workers: []gardencorev1beta1.Worker{cpuPool, supportedPool}},
			},
		}
		cloudProfile = &gardencorev1beta1.CloudProfile{
			TypeMeta: metav1.TypeMeta{APIVersion: "core.gardener.cloud/v1beta1", Kind: "CloudProfile"},
			Spec: gardencorev1beta1.CloudProfileSpec{MachineTypes: []gardencorev1beta1.MachineType{
				{Name: "no-gpu", GPU: resource.MustParse("0")},
				{Name: "one-gpu", GPU: resource.MustParse("1")},
			}},
		}
		resourceManager = &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "gardener-resource-manager"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "gardener-resource-manager",
				Args: []string{"--config=x", "--extra-target-namespace=gpu-operator"},
			}}}}},
		}
		installed = nil
		inShoot = nil
		shootClientErr = nil
	})

	start := func() extension.Actuator {
		GinkgoHelper()
		var objects []client.Object
		if shoot != nil || cloudProfile != nil {
			objects = append(objects, &extensionsv1alpha1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: namespace},
				Spec:       extensionsv1alpha1.ClusterSpec{Shoot: raw(shoot), CloudProfile: raw(cloudProfile)},
			})
		}
		if resourceManager != nil {
			objects = append(objects, resourceManager)
		}
		if installed != nil {
			objects = append(objects, installed)
		}

		writes = nil
		// The app uses the same scheme.
		scheme := extensionscontroller.ExtensionsScheme
		record := func(verb string, object client.Object) {
			gvk, err := apiutil.GVKForObject(object, scheme)
			Expect(err).NotTo(HaveOccurred())
			writes = append(writes, verb+" "+gvk.Kind)
		}
		seed = fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.CreateOption) error {
				record("create", object)
				return c.Create(ctx, object, opts...)
			},
			Update: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.UpdateOption) error {
				record("update", object)
				return c.Update(ctx, object, opts...)
			},
			Patch: func(ctx context.Context, c client.WithWatch, object client.Object, patch client.Patch, opts ...client.PatchOption) error {
				record("patch", object)
				return c.Patch(ctx, object, patch, opts...)
			},
			Delete: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.DeleteOption) error {
				record("delete", object)
				return c.Delete(ctx, object, opts...)
			},
		}).Build()

		shootClients = 0
		shootClientTimeout = 0
		return lifecycle.NewActuator(seed, func(ctx context.Context, _ client.Client, ns string) (client.Client, error) {
			Expect(ns).To(Equal(namespace))
			shootClients++
			if deadline, ok := ctx.Deadline(); ok {
				shootClientTimeout = time.Until(deadline)
			}
			if shootClientErr != nil {
				return nil, shootClientErr
			}
			// This client knows no kind, like one for a shoot without NVIDIA's CRDs.
			return fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(inShoot...).Build(), nil
		})
	}

	// managedResource returns ours, or nil if it doesn't exist.
	managedResource := func(ctx context.Context) *resourcesv1alpha1.ManagedResource {
		GinkgoHelper()
		mr := &resourcesv1alpha1.ManagedResource{}
		err := seed.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "extension-gpu-nvidia"}, mr)
		if apierrors.IsNotFound(err) {
			return nil
		}
		Expect(err).NotTo(HaveOccurred())
		return mr
	}

	// objectsOf returns the content of the Secret that the ManagedResource refers to.
	objectsOf := func(ctx context.Context, mr *resourcesv1alpha1.ManagedResource) []*unstructured.Unstructured {
		GinkgoHelper()
		Expect(mr.Spec.SecretRefs).To(HaveLen(1))
		secret := &corev1.Secret{}
		Expect(seed.Get(ctx, client.ObjectKey{Namespace: namespace, Name: mr.Spec.SecretRefs[0].Name}, secret)).To(Succeed())
		Expect(secret.Data).To(HaveLen(1))

		var objects []*unstructured.Unstructured
		for _, compressed := range secret.Data {
			decoder := utilyaml.NewYAMLOrJSONDecoder(brotli.NewReader(bytes.NewReader(compressed)), 1024)
			for {
				object := &unstructured.Unstructured{}
				err := decoder.Decode(object)
				if errors.Is(err, io.EOF) {
					break
				}
				Expect(err).NotTo(HaveOccurred())
				objects = append(objects, object)
			}
		}
		return objects
	}

	// removeFinalizer does what the resource manager does when the objects in the shoot are gone.
	removeFinalizer := func(ctx context.Context) {
		GinkgoHelper()
		mr := managedResource(ctx)
		mr.Finalizers = nil
		Expect(seed.Update(ctx, mr)).To(Succeed())
	}

	ours := func() *resourcesv1alpha1.ManagedResource {
		return &resourcesv1alpha1.ManagedResource{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "extension-gpu-nvidia", Finalizers: []string{finalizer}},
			Spec: resourcesv1alpha1.ManagedResourceSpec{
				SecretRefs:  []corev1.LocalObjectReference{{Name: "managedresource-extension-gpu-nvidia-12345678"}},
				KeepObjects: ptr.To(false),
			},
		}
	}

	beingDeleted := func(mr *resourcesv1alpha1.ManagedResource) *resourcesv1alpha1.ManagedResource {
		mr.DeletionTimestamp = ptr.To(metav1.Now())
		return mr
	}

	foreignNamespace := shootObject("v1", "Namespace", "gpu-operator", nil)

	Describe("Reconcile", func() {
		Describe("hibernation", func() {
			// The first reconcile with this setting runs while the nodes still exist.
			BeforeEach(func() {
				shoot.Spec.Hibernation = &gardencorev1beta1.Hibernation{Enabled: ptr.To(true)}
				shoot.Status.IsHibernated = false
			})

			It("doesn't install", func(ctx SpecContext) {
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(BeEmpty())
				Expect(shootClients).To(BeZero())
			})

			It("doesn't remove", func(ctx SpecContext) {
				shoot.Spec.Provider.Workers = []gardencorev1beta1.Worker{cpuPool}
				installed = ours()
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(BeEmpty())
			})

			It("doesn't look at the providerConfig", func(ctx SpecContext) {
				ex.Spec.ProviderConfig = &runtime.RawExtension{Raw: []byte(`{"a":1}`)}
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
			})
		})

		DescribeTable("refuses a providerConfig, even without a GPU pool", func(ctx SpecContext, config string) {
			ex.Spec.ProviderConfig = &runtime.RawExtension{Raw: []byte(config)}
			shoot.Spec.Provider.Workers = []gardencorev1beta1.Worker{cpuPool}
			installed = ours()

			err := start().Reconcile(ctx, GinkgoLogr, ex)
			Expect(err).To(MatchError(ContainSubstring("providerConfig")))
			Expect(v1beta1helper.ExtractErrorCodes(err)).To(ConsistOf(gardencorev1beta1.ErrorConfigurationProblem))
			Expect(writes).To(BeEmpty())
		},
			Entry("with a setting", `{"a":1}`),
			Entry("with only a type", `{"apiVersion":"v1","kind":"Config"}`),
			Entry("that isn't an object", `[]`),
			Entry("that isn't JSON", `{`),
		)

		DescribeTable("accepts an empty providerConfig", func(ctx SpecContext, config *runtime.RawExtension) {
			ex.Spec.ProviderConfig = config
			Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
			Expect(managedResource(ctx)).NotTo(BeNil())
		},
			Entry("nil", nil),
			Entry("without content", &runtime.RawExtension{}),
			Entry("only whitespace", &runtime.RawExtension{Raw: []byte(" \n")}),
			Entry("null", &runtime.RawExtension{Raw: []byte("null")}),
			Entry("null with whitespace", &runtime.RawExtension{Raw: []byte(" null\n")}),
			Entry("{}", &runtime.RawExtension{Raw: []byte("{}")}),
			Entry("{} with whitespace", &runtime.RawExtension{Raw: []byte(" {\n } ")}),
		)

		Describe("without a supported GPU pool", func() {
			DescribeTable("doesn't install", func(ctx SpecContext, pools ...gardencorev1beta1.Worker) {
				shoot.Spec.Provider.Workers = pools
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(BeEmpty())
				Expect(shootClients).To(BeZero())
			},
				Entry("no pool"),
				Entry("no GPU pool", cpuPool),
				Entry("an unsupported pool", unsupportedPool),
				Entry("an unknown pool", unknownPool),
				Entry("an unsupported and an unknown pool", unsupportedPool, unknownPool),
			)

			DescribeTable("removes ours without waiting", func(ctx SpecContext, pools ...gardencorev1beta1.Worker) {
				shoot.Spec.Provider.Workers = pools
				installed = ours()
				resourceManager = nil // The removal must not depend on it.

				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(managedResource(ctx).DeletionTimestamp).NotTo(BeNil())
				Expect(*managedResource(ctx).Spec.KeepObjects).To(BeFalse())
				Expect(shootClients).To(BeZero())
			},
				Entry("no pool"),
				Entry("no GPU pool", cpuPool),
				Entry("an unsupported pool", cpuPool, unsupportedPool),
			)

			DescribeTable("keeps ours", func(ctx SpecContext, pools ...gardencorev1beta1.Worker) {
				shoot.Spec.Provider.Workers = pools
				installed = ours()
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(BeEmpty())
			},
				Entry("an unknown pool", cpuPool, unknownPool),
				Entry("an unsupported and an unknown pool", unsupportedPool, unknownPool),
			)

			It("succeeds while ours is still being deleted", func(ctx SpecContext) {
				shoot.Spec.Provider.Workers = []gardencorev1beta1.Worker{cpuPool}
				installed = beingDeleted(ours())
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
			})
		})

		Describe("with a supported GPU pool", func() {
			DescribeTable("installs", func(ctx SpecContext, pools ...gardencorev1beta1.Worker) {
				shoot.Spec.Provider.Workers = pools
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(shootClients).To(Equal(1))

				mr := managedResource(ctx)
				Expect(mr).NotTo(BeNil())
				Expect(*mr.Spec.KeepObjects).To(BeFalse())
				Expect(mr.Spec.Class).To(BeNil()) // This is the class of the shoot's resource manager.
				Expect(mr.Labels).To(HaveKeyWithValue("origin", "gardener-extension-gpu-nvidia"))
				Expect(objectsOf(ctx, mr)).To(HaveLen(28))
			},
				Entry("alone", supportedPool),
				Entry("next to unsupported and unknown ones", unsupportedPool, unknownPool, supportedPool),
			)

			It("puts the operator on nodes for system components", func(ctx SpecContext) {
				system := pool("system", "no-gpu", "gardenlinux")
				system.SystemComponents = &gardencorev1beta1.WorkerSystemComponents{Allow: true}
				system.Taints = []corev1.Taint{{Key: "dedicated", Value: "system", Effect: corev1.TaintEffectNoSchedule}}
				other := pool("other", "no-gpu", "gardenlinux")
				other.SystemComponents = &gardencorev1beta1.WorkerSystemComponents{Allow: false}
				other.Taints = []corev1.Taint{{Key: "dedicated", Value: "other", Effect: corev1.TaintEffectNoSchedule}}
				shoot.Spec.Provider.Workers = []gardencorev1beta1.Worker{system, other, supportedPool}

				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				objects := objectsOf(ctx, managedResource(ctx))
				i := slices.IndexFunc(objects, func(object *unstructured.Unstructured) bool {
					return object.GetKind() == "Deployment" && object.GetName() == "gpu-operator"
				})
				Expect(i).NotTo(Equal(-1))
				deployment := &appsv1.Deployment{}
				Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(objects[i].Object, deployment)).To(Succeed())
				Expect(deployment.Spec.Template.Spec.Tolerations).To(ConsistOf(corev1.Toleration{
					Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule,
				}))
			})

			DescribeTable("fails while ours is still being deleted", func(ctx SpecContext, resourceManagerArgs ...string) {
				installed = beingDeleted(ours())
				resourceManager.Spec.Template.Spec.Containers[0].Args = resourceManagerArgs
				err := start().Reconcile(ctx, GinkgoLogr, ex)
				Expect(err).To(MatchError(And(ContainSubstring("still being deleted"), ContainSubstring("conditions of the namespace gpu-operator"))))
				Expect(v1beta1helper.ExtractErrorCodes(err)).To(BeEmpty())
				Expect(writes).To(BeEmpty())
				Expect(shootClients).To(BeZero())
			},
				Entry("and the resource manager has our argument", "--extra-target-namespace=gpu-operator"),
				Entry("and the resource manager doesn't have our argument"),
			)

			It("doesn't keep the objects anymore if a migration was stopped", func(ctx SpecContext) {
				installed = ours()
				installed.Spec.KeepObjects = ptr.To(true)
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(managedResource(ctx).Spec.KeepObjects).To(HaveValue(BeFalse()))
			})

			Describe("if the resource manager can't manage our namespace", func() {
				expectError := func(ctx context.Context) {
					GinkgoHelper()
					err := start().Reconcile(ctx, GinkgoLogr, ex)
					Expect(err).To(MatchError(ContainSubstring("gardener-resource-manager")))
					Expect(v1beta1helper.ExtractErrorCodes(err)).To(BeEmpty())
					Expect(writes).To(BeEmpty())
					Expect(shootClients).To(BeZero())
				}

				It("fails without the argument", func(ctx SpecContext) {
					resourceManager.Spec.Template.Spec.Containers[0].Args = []string{"--extra-target-namespace=another"}
					expectError(ctx)
				})

				It("fails without the argument if ours is installed", func(ctx SpecContext) {
					resourceManager.Spec.Template.Spec.Containers[0].Args = nil
					installed = ours()
					expectError(ctx)
				})

				It("fails without the Deployment", func(ctx SpecContext) {
					resourceManager = nil
					expectError(ctx)
				})
			})

			It("doesn't install next to a foreign installation, and looks again each time with a new client", func(ctx SpecContext) {
				inShoot = []client.Object{foreignNamespace}
				actuator := start()
				Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(BeEmpty())
				Expect(shootClients).To(Equal(2))
			})

			It("fails if it can't look for a foreign installation", func(ctx SpecContext) {
				shootClientErr = errors.New("no credentials")
				err := start().Reconcile(ctx, GinkgoLogr, ex)
				Expect(err).To(MatchError(shootClientErr))
				Expect(v1beta1helper.ExtractErrorCodes(err)).To(BeEmpty())
				Expect(writes).To(BeEmpty())
			})

			// Otherwise, a few shoots whose API server never answers could occupy all workers.
			It("doesn't wait long for the shoot", func(ctx SpecContext) {
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(shootClientTimeout).To(BeNumerically("~", 30*time.Second, 5*time.Second))
			})

			It("doesn't look for a foreign installation if ours exists", func(ctx SpecContext) {
				inShoot = []client.Object{foreignNamespace}
				installed = ours()
				Expect(start().Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(shootClients).To(BeZero())

				mr := managedResource(ctx)
				Expect(mr.Spec.SecretRefs).NotTo(Equal(ours().Spec.SecretRefs))
				Expect(objectsOf(ctx, mr)).To(HaveLen(28))
			})

			It("changes nothing if nothing changed", func(ctx SpecContext) {
				// Gardener returns tolerations with the same key in a random order.
				for _, value := range []string{"a", "b", "c", "d"} {
					shoot.Spec.Provider.Workers[0].Taints = append(shoot.Spec.Provider.Workers[0].Taints,
						corev1.Taint{Key: "dedicated", Value: value, Effect: corev1.TaintEffectNoSchedule})
				}
				actuator := start()
				Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				Expect(writes).To(Equal([]string{"create Secret", "create ManagedResource"}))

				for range 5 {
					Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				}
				Expect(writes).To(HaveLen(2))
			})

			It("leaves the old Secret to Gardener's garbage collector if the content changed", func(ctx SpecContext) {
				actuator := start()
				Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				before := managedResource(ctx)

				cluster := &extensionsv1alpha1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: namespace}}
				shoot.Spec.Provider.Workers[0].Taints = []corev1.Taint{{Key: "new", Effect: corev1.TaintEffectNoSchedule}}
				Expect(seed.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
				cluster.Spec.Shoot = raw(shoot)
				Expect(seed.Update(ctx, cluster)).To(Succeed())
				Expect(actuator.Reconcile(ctx, GinkgoLogr, ex)).To(Succeed())
				after := managedResource(ctx)

				oldName, newName := before.Spec.SecretRefs[0].Name, after.Spec.SecretRefs[0].Name
				Expect(newName).NotTo(Equal(oldName))

				// The collector deletes Secrets with this label that no annotation of this kind names.
				secrets := &corev1.SecretList{}
				Expect(seed.List(ctx, secrets, client.InNamespace(namespace),
					client.MatchingLabels{"resources.gardener.cloud/garbage-collectable-reference": "true"})).To(Succeed())
				Expect(secrets.Items).To(ConsistOf(HaveField("Name", oldName), HaveField("Name", newName)))
				Expect(after.Annotations).To(HaveLen(1))
				Expect(after.Annotations).To(ContainElement(newName))
			})
		})

		DescribeTable("fails if the Cluster is incomplete, and keeps ours", func(ctx SpecContext, change func()) {
			change()
			installed = ours()
			Expect(start().Reconcile(ctx, GinkgoLogr, ex)).NotTo(Succeed())
			Expect(writes).To(BeEmpty())
		},
			Entry("no CloudProfile", func() { cloudProfile = nil }),
			Entry("no Shoot", func() { shoot = nil }),
			Entry("no Cluster", func() { shoot, cloudProfile = nil, nil }),
		)
	})

	Describe("Restore", func() {
		// Migrate keeps these.
		keptByMigrate := func() []client.Object {
			origin := map[string]string{"resources.gardener.cloud/origin": ourOrigin}
			kept := []client.Object{
				shootObject("v1", "Namespace", "gpu-operator", origin),
				shootObject("nvidia.com/v1", "ClusterPolicy", "cluster-policy", origin),
			}
			for _, name := range gpuoperator.CRDNames() {
				kept = append(kept, shootObject("apiextensions.k8s.io/v1", "CustomResourceDefinition", name, origin))
			}
			return kept
		}

		// Without a ManagedResource in the new seed, nobody would update or remove the operator anymore. NFD doesn't
		// matter after the installation, so it must not matter after a migration.
		It("takes over our installation although a tenant has installed Node Feature Discovery since", func(ctx SpecContext) {
			nfd := shootObject("apps/v1", "Deployment", "nfd-master", nil)
			nfd.SetNamespace("tenant")
			nfd.SetLabels(map[string]string{"app.kubernetes.io/name": "node-feature-discovery"})
			inShoot = append(keptByMigrate(), nfd)

			Expect(start().Restore(ctx, GinkgoLogr, ex)).To(Succeed())
			Expect(managedResource(ctx)).NotTo(BeNil())
		})

		It("installs over our own objects from before the migration", func(ctx SpecContext) {
			inShoot = keptByMigrate()

			Expect(start().Restore(ctx, GinkgoLogr, ex)).To(Succeed())
			Expect(shootClients).To(Equal(1))
			mr := managedResource(ctx)
			Expect(mr).NotTo(BeNil())
			Expect(*mr.Spec.KeepObjects).To(BeFalse())
			Expect(objectsOf(ctx, mr)).To(HaveLen(28))
		})

		It("doesn't install next to a foreign installation", func(ctx SpecContext) {
			inShoot = []client.Object{foreignNamespace}
			Expect(start().Restore(ctx, GinkgoLogr, ex)).To(Succeed())
			Expect(writes).To(BeEmpty())
		})

		It("does nothing during hibernation", func(ctx SpecContext) {
			shoot.Spec.Hibernation = &gardencorev1beta1.Hibernation{Enabled: ptr.To(true)}
			Expect(start().Restore(ctx, GinkgoLogr, ex)).To(Succeed())
			Expect(writes).To(BeEmpty())
			Expect(shootClients).To(BeZero())
		})
	})

	Describe("the operations that remove ours", func() {
		BeforeEach(func() {
			DeferCleanup(test.WithVar(&managedresources.IntervalWait, 5*time.Millisecond))
			// They may only need the ManagedResource.
			shoot, cloudProfile, resourceManager = nil, nil, nil
			installed = ours()
		})

		type operation func(extension.Actuator, context.Context) error
		remove := operation(func(a extension.Actuator, ctx context.Context) error { return a.Delete(ctx, GinkgoLogr, ex) })
		migrate := operation(func(a extension.Actuator, ctx context.Context) error { return a.Migrate(ctx, GinkgoLogr, ex) })
		forceRemove := operation(func(a extension.Actuator, ctx context.Context) error { return a.ForceDelete(ctx, GinkgoLogr, ex) })

		DescribeTable("wait until it is gone", func(ctx SpecContext, run operation, expectedWrites []string, keepObjects bool) {
			actuator := start()
			done := make(chan error, 1)
			go func() { done <- run(actuator, ctx) }()

			Eventually(func() *metav1.Time { return managedResource(ctx).DeletionTimestamp }).ShouldNot(BeNil())
			Expect(*managedResource(ctx).Spec.KeepObjects).To(Equal(keepObjects))
			Consistently(done, "100ms").ShouldNot(Receive())
			before := slices.DeleteFunc(slices.Clone(writes), func(write string) bool { return write == "delete Secret" })
			Expect(before).To(Equal(expectedWrites))

			removeFinalizer(ctx)
			Eventually(done).Should(Receive(BeNil()))
			Expect(managedResource(ctx)).To(BeNil())
			Expect(shootClients).To(BeZero())
		},
			// The resource manager may no longer manage our namespace, so an update before the deletion would fail there.
			Entry("Delete, without an update", remove, []string{"delete ManagedResource"}, false),
			Entry("Migrate, which keeps the objects", migrate, []string{"patch ManagedResource", "delete ManagedResource"}, true),
		)

		DescribeTable("stop waiting when the context ends", func(ctx SpecContext, run operation) {
			short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			actuator := start()
			done := make(chan error, 1)
			go func() { done <- run(actuator, short) }()
			Eventually(done).Should(Receive(MatchError(ContainSubstring("deadline exceeded"))))
		},
			Entry("Delete", remove),
			Entry("Migrate", migrate),
		)

		DescribeTable("wait for 2 minutes at most, because gardenlet only waits for 3", func(ctx SpecContext, run operation) {
			start()
			var remaining time.Duration
			c := interceptor.NewClient(seed.(client.WithWatch), interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
					err := c.Get(ctx, key, object, opts...)
					if err == nil && object.GetDeletionTimestamp() != nil {
						deadline, ok := ctx.Deadline()
						Expect(ok).To(BeTrue())
						remaining = time.Until(deadline)
						return errors.New("enough")
					}
					return err
				},
			})
			// SpecContext has no deadline here, so it comes from the actuator.
			Expect(run(lifecycle.NewActuator(c, nil), ctx)).To(MatchError(ContainSubstring("enough")))
			Expect(remaining).To(BeNumerically("~", 2*time.Minute, 5*time.Second))
		},
			Entry("Delete", remove),
			Entry("Migrate", migrate),
		)

		It("ForceDelete doesn't wait", func(ctx SpecContext) {
			Expect(forceRemove(start(), ctx)).To(Succeed())
			Expect(managedResource(ctx).DeletionTimestamp).NotTo(BeNil())
			Expect(shootClients).To(BeZero())
		})

		DescribeTable("succeed if ours isn't installed", func(ctx SpecContext, run operation) {
			installed = nil
			Expect(run(start(), ctx)).To(Succeed())
			Expect(managedResource(ctx)).To(BeNil())
		},
			Entry("Delete", remove),
			Entry("Migrate", migrate),
			Entry("ForceDelete", forceRemove),
		)
	})
})

// shootObject returns an object for a client that knows no kind.
func shootObject(apiVersion, kind, name string, annotations map[string]string) client.Object {
	return &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: apiVersion, Kind: kind},
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations},
	}
}

// raw returns the object as the Cluster resource holds it.
func raw[T any](object *T) runtime.RawExtension {
	GinkgoHelper()
	if object == nil {
		return runtime.RawExtension{}
	}
	data, err := json.Marshal(object)
	Expect(err).NotTo(HaveOccurred())
	return runtime.RawExtension{Raw: data}
}
