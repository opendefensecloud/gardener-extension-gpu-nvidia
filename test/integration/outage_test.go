// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	resourcemanagerconfigv1alpha1 "github.com/gardener/gardener/pkg/apis/config/resourcemanager/v1alpha1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/chartrenderer"
	resourcemanagerclient "github.com/gardener/gardener/pkg/resourcemanager/client"
	resourcemanagerhealth "github.com/gardener/gardener/pkg/resourcemanager/controller/health/health"
	"github.com/gardener/gardener/pkg/resourcemanager/controller/health/progressing"
	"github.com/gardener/gardener/pkg/resourcemanager/controller/managedresource"
	resourcemanagerpredicate "github.com/gardener/gardener/pkg/resourcemanager/predicate"
	"github.com/gardener/gardener/pkg/utils/kubernetes/health"
	"github.com/gardener/gardener/pkg/utils/managedresources"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/chart/v2/util"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	controllerconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// An API server alone starts no pods, so for Gardener the extension is down all the time.
var _ = Describe("An outage of the extension", func() {
	const (
		name      = "extension-gpu-nvidia-abcde"
		namespace = "extension-" + name
		skip      = `resources.gardener.cloud/skip-health-check: "true"`
	)

	// gardenlet and the health check of the seed read these three conditions. While one of them is bad, gardenlet reconciles
	// no shoot on this seed.
	It("doesn't make the seed unhealthy", func(ctx SpecContext) {
		restConfig := startAPIServer()
		c, err := client.New(restConfig, client.Options{Scheme: resourcemanagerclient.CombinedScheme})
		Expect(err).NotTo(HaveOccurred())
		for _, n := range []string{v1beta1constants.GardenNamespace, namespace} {
			Expect(c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n}})).To(Succeed())
		}
		startSeedResourceManager(ctx, restConfig)

		chart := renderChart(restConfig, name, namespace)
		Expect(strings.Count(chart, skip)).To(Equal(1))
		install := func(manifest string) {
			GinkgoHelper()
			Expect(managedresources.Create(ctx, c, v1beta1constants.GardenNamespace, name, nil, false,
				v1beta1constants.SeedResourceManagerClass, map[string][]byte{"chart.yaml": []byte(manifest)}, nil, nil, nil)).To(Succeed())
		}
		check := func(check func(*resourcesv1alpha1.ManagedResource) error) func(context.Context) error {
			return func(ctx context.Context) error {
				managedResource := &resourcesv1alpha1.ManagedResource{}
				if err := c.Get(ctx, client.ObjectKey{Namespace: v1beta1constants.GardenNamespace, Name: name}, managedResource); err != nil {
					return err
				}
				return check(managedResource)
			}
		}

		// Without this, the test wouldn't show that it is the annotation that makes the difference.
		install(strings.ReplaceAll(chart, skip, ""))
		Eventually(ctx, check(health.CheckManagedResourceApplied)).Should(Succeed())
		Eventually(ctx, check(health.CheckManagedResourceHealthy)).Should(MatchError(ContainSubstring("/gardener-extension-gpu-nvidia\" is unhealthy")))
		Eventually(ctx, check(health.CheckManagedResourceProgressing)).Should(MatchError(ContainSubstring("is True")))

		install(chart)
		for _, condition := range []func(*resourcesv1alpha1.ManagedResource) error{
			health.CheckManagedResourceApplied, health.CheckManagedResourceHealthy, health.CheckManagedResourceProgressing,
		} {
			Eventually(ctx, check(condition)).Should(Succeed())
		}
		Consistently(ctx, check(func(managedResource *resourcesv1alpha1.ManagedResource) error {
			return errors.Join(health.CheckManagedResource(managedResource), health.CheckManagedResourceProgressing(managedResource))
		})).WithTimeout(5 * time.Second).Should(Succeed())

		deployment := &appsv1.Deployment{}
		Expect(c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: "gardener-extension-gpu-nvidia"}, deployment)).To(Succeed())
		Expect(health.CheckDeployment(deployment)).NotTo(Succeed())
	})
})

// renderChart renders our chart with the code that gardenlet uses.
func renderChart(restConfig *rest.Config, release, namespace string) string {
	GinkgoHelper()
	chart, err := loader.LoadDir("../../charts/gardener-extension-gpu-nvidia")
	Expect(err).NotTo(HaveOccurred())
	file, err := util.Save(chart, GinkgoT().TempDir())
	Expect(err).NotTo(HaveOccurred())
	archive, err := os.ReadFile(file)
	Expect(err).NotTo(HaveOccurred())

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(restConfig)
	Expect(err).NotTo(HaveOccurred())
	version, err := discoveryClient.ServerVersion()
	Expect(err).NotTo(HaveOccurred())
	// The API server here has no VerticalPodAutoscaler.
	values := map[string]any{"vpa": map[string]any{"enabled": false}}
	rendered, err := chartrenderer.NewWithServerVersion(version).RenderArchive(archive, release, namespace, values)
	Expect(err).NotTo(HaveOccurred())
	return string(rendered.Manifest())
}

// startSeedResourceManager starts the part of the seed's gardener-resource-manager that applies ManagedResources and
// checks their health. It stops after the test.
func startSeedResourceManager(ctx context.Context, restConfig *rest.Config) {
	GinkgoHelper()
	mgr, err := manager.New(restConfig, manager.Options{
		Scheme:     resourcemanagerclient.CombinedScheme,
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: controllerconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	Expect(err).NotTo(HaveOccurred())

	classFilter := resourcemanagerpredicate.NewClassFilter(v1beta1constants.SeedResourceManagerClass)
	config := resourcemanagerconfigv1alpha1.ManagedResourceControllerConfig{}
	resourcemanagerconfigv1alpha1.SetDefaults_ManagedResourceControllerConfig(&config)
	Expect((&managedresource.Reconciler{
		Config:                    config,
		ClassFilter:               classFilter,
		ClusterID:                 seedID,
		GarbageCollectorActivated: true,
	}).AddToManager(mgr, mgr, mgr)).To(Succeed())

	healthConfig := resourcemanagerconfigv1alpha1.HealthControllerConfig{SyncPeriod: &metav1.Duration{Duration: time.Second}}
	resourcemanagerconfigv1alpha1.SetDefaults_HealthControllerConfig(&healthConfig)
	Expect((&resourcemanagerhealth.Reconciler{Config: healthConfig, ClassFilter: classFilter}).AddToManager(mgr, mgr, mgr, seedID)).To(Succeed())
	Expect((&progressing.Reconciler{Config: healthConfig, ClassFilter: classFilter}).AddToManager(ctx, mgr, mgr, mgr, seedID)).To(Succeed())

	runInBackground(func(ctx context.Context) {
		Expect(mgr.Start(ctx)).To(Succeed())
	})
}
