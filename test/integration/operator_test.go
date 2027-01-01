// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration_test

import (
	"context"
	"strings"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	"github.com/gardener/gardener/extensions/pkg/controller/extension"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/extensions"
	resourcemanagerclient "github.com/gardener/gardener/pkg/resourcemanager/client"
	"github.com/gardener/gardener/pkg/utils/kubernetes/health"
	. "github.com/gardener/gardener/pkg/utils/test/matchers"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/foreign"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	// controlPlaneNamespace is the shoot's namespace in the seed.
	controlPlaneNamespace = "shoot--a--b"
	// ourOrigin is what the resource manager writes on the objects of our ManagedResource.
	ourOrigin = seedID + ":" + controlPlaneNamespace + "/extension-gpu-nvidia"
)

var (
	cpuPool = pool("cpu", "no-gpu")
	gpuPool = pool("gpu", "one-gpu")
)

func pool(name, machineType string) gardencorev1beta1.Worker {
	return gardencorev1beta1.Worker{
		Name: name,
		Machine: gardencorev1beta1.Machine{
			Type:         machineType,
			Image:        &gardencorev1beta1.ShootMachineImage{Name: "gardenlinux", Version: ptr.To(osversions.Supported()[0])},
			Architecture: ptr.To("amd64"),
		},
	}
}

var _ = Describe("GPU Operator", func() {
	Describe("when GPU pools come and go", Ordered, func() {
		var l *landscape

		BeforeAll(func(ctx SpecContext) {
			l = newLandscape(ctx)
			startResourceManager(l.restConfig, metav1.NamespaceSystem, constants.OperatorNamespace)
		})

		It("is installed", func(ctx SpecContext) {
			l.install(ctx)
			l.expectOperator(ctx)
			l.expectOurCRDs(ctx)
		})

		It("goes with the last GPU pool, but its CRDs stay", func(ctx SpecContext) {
			l.setPools(ctx, cpuPool)
			Expect(l.actuator.Reconcile(ctx, GinkgoLogr, l.extension)).To(Succeed())

			Eventually(ctx, l.managedResourceError).Should(BeNotFoundError())
			l.expectNoOperator(ctx)
			l.expectOurCRDs(ctx)
		})

		It("is installed again with a new GPU pool", func(ctx SpecContext) {
			// What the removal left behind must not look like the installation of somebody else.
			shoot, err := l.newShootClient(ctx, nil, controlPlaneNamespace)
			Expect(err).NotTo(HaveOccurred())
			Expect(foreign.Find(ctx, shoot, controlPlaneNamespace, false)).To(BeEmpty())

			l.install(ctx)
			l.expectOperator(ctx)
			l.expectOurCRDs(ctx)
		})
	})

	It("isn't installed over the CRD of somebody else", func(ctx SpecContext) {
		l := newLandscape(ctx)
		startResourceManager(l.restConfig, metav1.NamespaceSystem, constants.OperatorNamespace)
		theirs := &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "nodefeatures.nfd.k8s-sigs.io",
				Annotations: map[string]string{"installed-by": "somebody else"},
			},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: "nfd.k8s-sigs.io",
				Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "nodefeatures", Kind: "NodeFeature"},
				Scope: apiextensionsv1.NamespaceScoped,
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
					Name: "v1alpha1", Served: true, Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
						Type: "object", Description: "This isn't our version.",
					}},
				}},
			},
		}
		Expect(l.client.Create(ctx, theirs)).To(Succeed())

		l.setPools(ctx, cpuPool, gpuPool)
		Expect(l.actuator.Reconcile(ctx, GinkgoLogr, l.extension)).To(Succeed())

		Expect(l.managedResourceError(ctx)).To(BeNotFoundError())
		current := &apiextensionsv1.CustomResourceDefinition{}
		Expect(l.client.Get(ctx, client.ObjectKeyFromObject(theirs), current)).To(Succeed())
		Expect(current.Annotations).To(Equal(theirs.Annotations))
		Expect(current.Labels).To(Equal(theirs.Labels))
		Expect(current.Spec).To(Equal(theirs.Spec))
	})

	// gardenlet removes our argument from the resource manager before Delete runs, if the extension is removed from a
	// living shoot.
	It("can be deleted when the resource manager no longer manages its namespace", func(ctx SpecContext) {
		l := newLandscape(ctx)
		stop := startResourceManager(l.restConfig, metav1.NamespaceSystem, constants.OperatorNamespace)
		l.install(ctx)
		stop()

		startResourceManager(l.restConfig, metav1.NamespaceSystem)
		// Without this, the test wouldn't show that the new resource manager really lacks the namespace.
		Eventually(ctx, l.appliedError).Should(MatchError(ContainSubstring("unknown namespace for the cache")))

		Expect(l.actuator.Delete(ctx, GinkgoLogr, l.extension)).To(Succeed())

		Expect(l.managedResourceError(ctx)).To(BeNotFoundError())
		l.expectNoOperator(ctx)
		l.expectOurCRDs(ctx)
	})

	It("stays in the shoot when the control plane moves to another seed", func(ctx SpecContext) {
		l := newLandscape(ctx)
		startResourceManager(l.restConfig, metav1.NamespaceSystem, constants.OperatorNamespace)
		l.install(ctx)

		Expect(l.actuator.Migrate(ctx, GinkgoLogr, l.extension)).To(Succeed())

		Expect(l.managedResourceError(ctx)).To(BeNotFoundError())
		l.expectOperator(ctx)
		l.expectOurCRDs(ctx)

		By("being managed again in the new seed, although a tenant has installed Node Feature Discovery since")
		labels := map[string]string{"app.kubernetes.io/name": "node-feature-discovery"}
		Expect(l.client.Create(ctx, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, Name: "nfd-master", Labels: labels},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "nfd-master", Image: "example.com/nfd-master"}}},
				},
			},
		})).To(Succeed())
		Expect(l.actuator.Restore(ctx, GinkgoLogr, l.extension)).To(Succeed())
		Eventually(ctx, l.appliedError).Should(Succeed())
	})
})

// landscape is a seed and a shoot that share one API server.
type landscape struct {
	restConfig *rest.Config
	client     client.Client
	actuator   extension.Actuator
	extension  *extensionsv1alpha1.Extension
	// kubernetesVersion is the version of the API server, and so the one of the shoot.
	kubernetesVersion string
}

// newLandscape starts an API server and creates what gardenlet creates in the seed before it calls us. There is no
// resource manager yet, only its Deployment.
func newLandscape(ctx context.Context) *landscape {
	GinkgoHelper()
	l := &landscape{restConfig: startAPIServer()}

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(l.restConfig)
	Expect(err).NotTo(HaveOccurred())
	version, err := discoveryClient.ServerVersion()
	Expect(err).NotTo(HaveOccurred())
	l.kubernetesVersion = strings.TrimPrefix(version.GitVersion, "v")

	l.client, err = client.New(l.restConfig, client.Options{Scheme: resourcemanagerclient.CombinedScheme})
	Expect(err).NotTo(HaveOccurred())
	startMissingControllers(l.client)

	name := v1beta1constants.DeploymentNameGardenerResourceManager
	labels := map[string]string{"app": name}
	l.extension = &extensionsv1alpha1.Extension{
		ObjectMeta: metav1.ObjectMeta{Namespace: controlPlaneNamespace, Name: constants.ExtensionType},
		Spec:       extensionsv1alpha1.ExtensionSpec{DefaultSpec: extensionsv1alpha1.DefaultSpec{Type: constants.ExtensionType}},
	}
	for _, object := range []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: controlPlaneNamespace}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Namespace: controlPlaneNamespace, Name: name},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: name, Image: "example.com/" + name, Args: []string{constants.TargetNamespaceArgument},
					}}},
				},
			},
		},
		l.extension,
	} {
		Expect(l.client.Create(ctx, object)).To(Succeed())
	}

	// The app uses the same scheme.
	seed, err := client.New(l.restConfig, client.Options{Scheme: extensionscontroller.ExtensionsScheme})
	Expect(err).NotTo(HaveOccurred())
	l.actuator = lifecycle.NewActuator(seed, l.newShootClient)
	return l
}

// newShootClient returns a client with the same options as in the app.
func (l *landscape) newShootClient(context.Context, client.Client, string) (client.Client, error) {
	return client.New(l.restConfig, client.Options{})
}

// setPools writes the Cluster like gardenlet does after the worker pools of the Shoot have changed.
func (l *landscape) setPools(ctx context.Context, pools ...gardencorev1beta1.Worker) {
	GinkgoHelper()
	shoot := &gardencorev1beta1.Shoot{Spec: gardencorev1beta1.ShootSpec{
		Kubernetes: gardencorev1beta1.Kubernetes{Version: l.kubernetesVersion},
		Provider:   gardencorev1beta1.Provider{Workers: pools},
	}}
	cloudProfile := &gardencorev1beta1.CloudProfile{Spec: gardencorev1beta1.CloudProfileSpec{
		MachineTypes: []gardencorev1beta1.MachineType{
			{Name: "no-gpu", GPU: resource.MustParse("0")},
			{Name: "one-gpu", GPU: resource.MustParse("1")},
		},
	}}
	Expect(extensions.SyncClusterResourceToSeed(ctx, l.client, controlPlaneNamespace, shoot, cloudProfile, nil)).To(Succeed())
}

// install lets the actuator install the GPU Operator and waits until the resource manager has applied it.
func (l *landscape) install(ctx context.Context) {
	GinkgoHelper()
	l.setPools(ctx, cpuPool, gpuPool)
	Expect(l.actuator.Reconcile(ctx, GinkgoLogr, l.extension)).To(Succeed())
	Eventually(ctx, l.appliedError).Should(Succeed())
}

// managedResourceError returns the error from reading our ManagedResource.
func (l *landscape) managedResourceError(ctx context.Context) error {
	_, err := l.managedResource(ctx)
	return err
}

// appliedError tells why the resource manager hasn't applied our ManagedResource. Whether the objects are healthy
// doesn't matter, because no controller creates the pods here.
func (l *landscape) appliedError(ctx context.Context) error {
	managedResource, err := l.managedResource(ctx)
	if err != nil {
		return err
	}
	return health.CheckManagedResourceApplied(managedResource)
}

func (l *landscape) managedResource(ctx context.Context) (*resourcesv1alpha1.ManagedResource, error) {
	managedResource := &resourcesv1alpha1.ManagedResource{}
	err := l.client.Get(ctx, client.ObjectKey{Namespace: controlPlaneNamespace, Name: "extension-gpu-nvidia"}, managedResource)
	return managedResource, err
}

// operatorObjects returns the most important objects of the GPU Operator, except for its CRDs.
func operatorObjects() []client.Object {
	return []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "gpu-operator"}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "gpu-operator", Name: "gpu-operator"}},
		&metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{APIVersion: "nvidia.com/v1", Kind: "ClusterPolicy"},
			ObjectMeta: metav1.ObjectMeta{Name: "cluster-policy"},
		},
	}
}

func (l *landscape) expectOperator(ctx context.Context) {
	GinkgoHelper()
	for _, object := range operatorObjects() {
		Expect(l.client.Get(ctx, client.ObjectKeyFromObject(object), object)).To(Succeed(), "%T", object)
		Expect(object.GetDeletionTimestamp()).To(BeNil(), "%T", object)
	}
}

// expectNoOperator checks that the operator is gone. That includes its namespace, although an API server alone never
// finishes the deletion of a namespace: startMissingControllers does that here.
func (l *landscape) expectNoOperator(ctx context.Context) {
	GinkgoHelper()
	for _, object := range operatorObjects() {
		Expect(l.client.Get(ctx, client.ObjectKeyFromObject(object), object)).To(BeNotFoundError(), "%T", object)
	}
}

// expectOurCRDs checks that all CRDs exist and still say that they are ours. A new installation depends on that.
func (l *landscape) expectOurCRDs(ctx context.Context) {
	GinkgoHelper()
	names := gpuoperator.CRDNames()
	Expect(names).To(HaveLen(8))
	for _, name := range names {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		Expect(l.client.Get(ctx, client.ObjectKey{Name: name}, crd)).To(Succeed(), name)
		Expect(crd.DeletionTimestamp).To(BeNil(), name)
		Expect(crd.Annotations).To(HaveKeyWithValue("resources.gardener.cloud/origin", ourOrigin), name)
	}
}
