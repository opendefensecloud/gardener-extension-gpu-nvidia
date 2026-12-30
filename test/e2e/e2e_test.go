// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

// Package e2e_test checks the extension on a kind cluster that is the seed and the shoot. The gardener-resource-manager,
// the GPU Operator and Node Feature Discovery are the real ones. Only the GPU and its driver are missing.
//
// Don't start these tests directly. run.sh creates the cluster for them.
package e2e_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	v1beta1helper "github.com/gardener/gardener/pkg/api/core/v1beta1/helper"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	// controlPlaneNamespace is the shoot's namespace in the seed, and the name of its Cluster.
	controlPlaneNamespace = "shoot--e2e--gpu"
	// extensionNamespace is the namespace that run.sh installs our chart in.
	extensionNamespace = "extension-gpu-nvidia"
	// operatorNamespace is the namespace of the GPU Operator in the shoot.
	operatorNamespace = "gpu-operator"
	// gpuPool is the name of the worker pool with GPUs in manifests/cluster.yaml.
	gpuPool = "gpu"
	// imageTimeout is for steps that wait for images from a registry. After a few failures, the kubelet tries again only
	// every few minutes.
	imageTimeout = 10 * time.Minute
)

func TestE2E(t *testing.T) {
	if os.Getenv("CI") != "true" {
		t.Fatal(`These tests need the cluster of run.sh and only run in CI, where the environment variable CI is "true".`)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "E2E Suite")
}

// The tests depend on each other, like the steps in the life of a shoot.
var _ = Describe("A shoot with a GPU pool", Ordered, func() {
	var (
		seed      client.Client
		clientset *kubernetes.Clientset
		// driverImage is the image that the driver pod must ask for. It doesn't exist.
		driverImage string
	)

	BeforeAll(func() {
		SetDefaultEventuallyTimeout(5 * time.Minute)
		SetDefaultEventuallyPollingInterval(time.Second)
		// Otherwise, Eventually has no timeout when it gets a context.
		EnforceDefaultTimeoutsWhenUsingContexts()

		driverImage = environment("E2E_DRIVER_IMAGE")
		// Only the file from run.sh, never a default one.
		restConfig, err := clientcmd.BuildConfigFromFlags("", environment("E2E_KUBECONFIG"))
		Expect(err).NotTo(HaveOccurred())
		clientset, err = kubernetes.NewForConfig(restConfig)
		Expect(err).NotTo(HaveOccurred())
		seed, err = client.New(restConfig, client.Options{Scheme: resourcemanagerclient.CombinedScheme})
		Expect(err).NotTo(HaveOccurred())
	})

	// condition returns a function that reads a condition from the status of the Extension.
	condition := func(conditionType gardencorev1beta1.ConditionType) func(context.Context) (gardencorev1beta1.Condition, error) {
		return func(ctx context.Context) (gardencorev1beta1.Condition, error) {
			extension := newExtension()
			if err := seed.Get(ctx, client.ObjectKeyFromObject(extension), extension); err != nil {
				return gardencorev1beta1.Condition{}, err
			}
			found := v1beta1helper.GetCondition(extension.Status.Conditions, conditionType)
			if found == nil {
				return gardencorev1beta1.Condition{}, fmt.Errorf("the Extension has no condition %s yet, its last operation is %+v", conditionType, extension.Status.LastOperation)
			}
			return *found, nil
		}
	}

	managedResourceError := func(ctx context.Context) error {
		managedResource := &resourcesv1alpha1.ManagedResource{}
		if err := seed.Get(ctx, client.ObjectKey{Namespace: controlPlaneNamespace, Name: "extension-gpu-nvidia"}, managedResource); err != nil {
			return err
		}
		return health.CheckManagedResource(managedResource)
	}

	It("has a resource manager with the argument of our webhook", func(ctx SpecContext) {
		const argument = "--extra-target-namespace=gpu-operator"
		// Without this, the test wouldn't show that the argument comes from the webhook.
		Expect(os.ReadFile(filepath.Join("manifests", "resource-manager.yaml"))).NotTo(ContainSubstring("extra-target-namespace"))

		deployment := &appsv1.Deployment{}
		Expect(seed.Get(ctx, client.ObjectKey{Namespace: controlPlaneNamespace, Name: "gardener-resource-manager"}, deployment)).To(Succeed())
		Expect(deployment.Spec.Template.Spec.Containers).To(HaveLen(1))
		Expect(deployment.Spec.Template.Spec.Containers[0].Args).To(ContainElement(argument))
	})

	It("waits for the GPU at first", func(ctx SpecContext) {
		version, err := clientset.Discovery().ServerVersion()
		Expect(err).NotTo(HaveOccurred())
		// The same order as in gardenlet.
		createFromManifest(ctx, seed, "cluster.yaml", map[string]string{
			"KUBERNETES_VERSION": strings.TrimPrefix(version.GitVersion, "v"),
			"OS_VERSION":         osversions.Supported()[0],
		})
		createFromManifest(ctx, seed, "extension.yaml", nil)

		// This lasts only for the minute that run.sh sets as the deadline, so nothing else may come before it.
		Eventually(ctx, condition(gardencorev1beta1.ShootEveryNodeReady)).Should(And(
			HaveField("Status", gardencorev1beta1.ConditionProgressing),
			HaveField("Message", ContainSubstring("offers 0 of 1 GPUs")),
		))
	})

	It("gets the GPU Operator", func(ctx SpecContext) {
		Eventually(ctx, managedResourceError).WithTimeout(imageTimeout).Should(Succeed())
	})

	It("asks for the driver image of its kernel and of Garden Linux", func(ctx SpecContext) {
		Eventually(ctx, func(ctx context.Context) ([]string, error) {
			pods := &corev1.PodList{}
			if err := seed.List(ctx, pods, client.InNamespace(operatorNamespace), client.MatchingLabels{"app.kubernetes.io/component": "nvidia-driver"}); err != nil {
				return nil, err
			}
			var images []string
			for _, pod := range pods.Items {
				for _, container := range pod.Spec.Containers {
					images = append(images, container.Image)
				}
			}
			return images, nil
		}).Should(ConsistOf(driverImage))
	})

	It("reports the missing driver after the deadline, and nothing else", func(ctx SpecContext) {
		// The driver pod first needs the images of its init containers.
		Eventually(ctx, condition(gardencorev1beta1.ShootEveryNodeReady)).WithTimeout(imageTimeout).Should(And(
			HaveField("Status", gardencorev1beta1.ConditionFalse),
			HaveField("Message", ContainSubstring("The image "+driverImage+" of its driver pod can't be pulled")),
		))

		// run.sh sets the deadline to one minute, and it can't start before the Extension exists. The check runs every 30
		// seconds, so a deadline that ends too early shows after 30 seconds. The rest is tolerance for the runner's clock.
		missing, err := condition(gardencorev1beta1.ShootEveryNodeReady)(ctx)
		Expect(err).NotTo(HaveOccurred())
		extension := newExtension()
		Expect(seed.Get(ctx, client.ObjectKeyFromObject(extension), extension)).To(Succeed())
		Expect(missing.LastTransitionTime.Time).To(BeTemporally(">=", extension.CreationTimestamp.Add(50*time.Second)))

		// The GPU Operator itself works. If it reported an error, this would become False after some minutes.
		Eventually(ctx, condition(gardencorev1beta1.ShootSystemComponentsHealthy)).Should(HaveField("Status", gardencorev1beta1.ConditionTrue))
	})

	It("loses the GPU Operator with its last GPU pool, but keeps the CRDs", func(ctx SpecContext) {
		cluster, err := extensions.GetCluster(ctx, seed, controlPlaneNamespace)
		Expect(err).NotTo(HaveOccurred())
		workers := &cluster.Shoot.Spec.Provider.Workers
		*workers = slices.DeleteFunc(*workers, func(worker gardencorev1beta1.Worker) bool { return worker.Name == gpuPool })
		Expect(*workers).To(HaveLen(1), "the pool without GPUs stays")
		Expect(extensions.SyncClusterResourceToSeed(ctx, seed, controlPlaneNamespace, cluster.Shoot, cluster.CloudProfile, cluster.Seed)).To(Succeed())

		// If somebody removes the extension from the Shoot, Delete waits 2 minutes at most for the same removal.
		Eventually(ctx, func(ctx context.Context) error {
			// Repeated, because the extension could see the first request before the new Cluster.
			if err := requestReconciliation(ctx, seed); err != nil {
				return err
			}
			return managedResourceError(ctx)
		}).WithTimeout(2 * time.Minute).WithPolling(10 * time.Second).Should(BeNotFoundError())

		for _, object := range []client.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: operatorNamespace}},
			&metav1.PartialObjectMetadata{
				TypeMeta:   metav1.TypeMeta{APIVersion: "nvidia.com/v1", Kind: "ClusterPolicy"},
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-policy"},
			},
		} {
			Expect(seed.Get(ctx, client.ObjectKeyFromObject(object), object)).To(BeNotFoundError(), "%T", object)
		}
		names := gpuoperator.CRDNames()
		Expect(names).To(HaveLen(8))
		for _, name := range names {
			crd := &apiextensionsv1.CustomResourceDefinition{}
			Expect(seed.Get(ctx, client.ObjectKey{Name: name}, crd)).To(Succeed(), name)
			Expect(crd.DeletionTimestamp).To(BeNil(), name)
		}

		// Only a successful check ends the False from before. Without one, the shoot would stay unhealthy.
		Eventually(ctx, condition(gardencorev1beta1.ShootEveryNodeReady)).Should(HaveField("Status", gardencorev1beta1.ConditionTrue))
		Eventually(ctx, condition(gardencorev1beta1.ShootSystemComponentsHealthy)).Should(HaveField("Status", gardencorev1beta1.ConditionTrue))
	})

	It("lets go of its Extension", func(ctx SpecContext) {
		extension := newExtension()
		Expect(seed.Delete(ctx, extension)).To(Succeed())
		Eventually(ctx, func(ctx context.Context) error {
			return seed.Get(ctx, client.ObjectKeyFromObject(extension), extension)
		}).Should(BeNotFoundError())
	})

	// This comes last, so that the log has everything that the extension does, from the installation to the deletion.
	It("never needs a permission that the extension lacks", func(ctx SpecContext) {
		pods := &corev1.PodList{}
		Expect(seed.List(ctx, pods, client.InNamespace(extensionNamespace))).To(Succeed())
		Expect(pods.Items).To(HaveLen(2), "one replica is the leader and one waits")
		for _, pod := range pods.Items {
			Expect(pod.Status.ContainerStatuses).To(HaveLen(1), pod.Name)
			log := readLog(ctx, clientset, pod, false)
			if pod.Status.ContainerStatuses[0].RestartCount > 0 {
				log += readLog(ctx, clientset, pod, true)
			}
			Expect(log).NotTo(BeEmpty(), pod.Name)
			forbidden := slices.DeleteFunc(strings.Split(log, "\n"), func(line string) bool {
				return !strings.Contains(strings.ToLower(line), "forbidden")
			})
			Expect(forbidden).To(BeEmpty(), pod.Name)
		}
	})
})

// environment returns the value of an environment variable that run.sh sets.
func environment(name string) string {
	GinkgoHelper()
	value := os.Getenv(name)
	Expect(value).NotTo(BeEmpty(), "run.sh must set %s", name)
	return value
}

// createFromManifest creates the object from a file in the directory manifests, after it has replaced every ${NAME}.
func createFromManifest(ctx context.Context, c client.Client, name string, values map[string]string) {
	GinkgoHelper()
	manifest, err := os.ReadFile(filepath.Join("manifests", name))
	Expect(err).NotTo(HaveOccurred())
	expanded := os.Expand(string(manifest), func(key string) string {
		Expect(values).To(HaveKey(key), name)
		return values[key]
	})
	object := &unstructured.Unstructured{}
	Expect(yaml.UnmarshalStrict([]byte(expanded), &object.Object)).To(Succeed(), name)
	Expect(c.Create(ctx, object, client.FieldValidation(metav1.FieldValidationStrict))).To(Succeed(), name)
}

func newExtension() *extensionsv1alpha1.Extension {
	return &extensionsv1alpha1.Extension{ObjectMeta: metav1.ObjectMeta{Namespace: controlPlaneNamespace, Name: "gpu-nvidia"}}
}

// requestReconciliation does what gardenlet does with the Extension whenever it reconciles the shoot.
func requestReconciliation(ctx context.Context, c client.Client) error {
	extension := newExtension()
	patch := client.MergeFrom(extension.DeepCopy())
	extension.Annotations = map[string]string{
		v1beta1constants.GardenerOperation: v1beta1constants.GardenerOperationReconcile,
		v1beta1constants.GardenerTimestamp: time.Now().UTC().Format(time.RFC3339Nano),
	}
	return c.Patch(ctx, extension, patch)
}

// readLog returns the log of the only container of a pod, or of the one before its last restart.
func readLog(ctx context.Context, clientset kubernetes.Interface, pod corev1.Pod, previous bool) string {
	GinkgoHelper()
	log, err := clientset.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{Previous: previous}).DoRaw(ctx)
	Expect(err).NotTo(HaveOccurred(), pod.Name)
	return string(log)
}
