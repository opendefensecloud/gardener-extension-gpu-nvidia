// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

//go:build integration

// Package integration_test runs our lifecycle code and Gardener's resource manager against a real API server.
package integration_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	resourcemanagerconfigv1alpha1 "github.com/gardener/gardener/pkg/apis/config/resourcemanager/v1alpha1"
	"github.com/gardener/gardener/pkg/controllerutils"
	"github.com/gardener/gardener/pkg/logger"
	resourcemanagerclient "github.com/gardener/gardener/pkg/resourcemanager/client"
	"github.com/gardener/gardener/pkg/resourcemanager/controller/managedresource"
	resourcemanagerpredicate "github.com/gardener/gardener/pkg/resourcemanager/predicate"
	kubernetesclient "github.com/gardener/gardener/pkg/utils/kubernetes/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	controllerconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

// seedID is the ID of the seed that the resource manager writes into the origin annotation.
const seedID = "seed"

func TestIntegration(t *testing.T) {
	// People also set CI on their own machines, but only GitHub's runners have GITHUB_ACTIONS.
	if os.Getenv("CI") != "true" || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Fatal(`These tests start a Kubernetes API server and only run in CI, where the environment variables CI and GITHUB_ACTIONS are "true".`)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Integration Suite")
}

var _ = BeforeSuite(func() {
	// Ginkgo prints what is written here only if a test fails.
	logf.SetLogger(logger.MustNewZapLogger(logger.InfoLevel, logger.FormatText, zap.WriteTo(GinkgoWriter)))

	SetDefaultEventuallyTimeout(time.Minute)
	SetDefaultEventuallyPollingInterval(200 * time.Millisecond)
	// Otherwise, Eventually has no timeout when it gets a context.
	EnforceDefaultTimeoutsWhenUsingContexts()
})

// startAPIServer starts a new API server that has Gardener's CRDs, and stops it after the test.
func startAPIServer() *rest.Config {
	GinkgoHelper()
	environment := &envtest.Environment{
		CRDDirectoryPaths:     gardenerCRDs(),
		ErrorIfCRDPathMissing: true,
		// Never use a cluster from a kubeconfig, whatever the environment variables say.
		UseExistingCluster: ptr.To(false),
	}
	restConfig, err := environment.Start()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(environment.Stop)
	return restConfig
}

// gardenerCRDs returns the paths of the CRDs that a seed has, in the version of Gardener that we build with.
func gardenerCRDs() []string {
	GinkgoHelper()
	directory, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/gardener/gardener").Output()
	Expect(err).NotTo(HaveOccurred())

	var paths []string
	for _, name := range []string{
		"extensions.gardener.cloud_clusters",
		"extensions.gardener.cloud_extensions",
		"resources.gardener.cloud_managedresources",
	} {
		paths = append(paths, filepath.Join(strings.TrimSpace(string(directory)), "example", "seed-crds", "10-crd-"+name+".yaml"))
	}
	return paths
}

// startResourceManager starts the part of a shoot's gardener-resource-manager that applies and deletes the objects of
// ManagedResources. It is set up like in Gardener, with one cache for the seed and one for the shoot. The latter only
// has the target namespaces. The returned function stops it. That also happens after the test.
func startResourceManager(restConfig *rest.Config, targetNamespaces ...string) (stop func()) {
	GinkgoHelper()
	mgr, err := manager.New(restConfig, manager.Options{
		Scheme:  resourcemanagerclient.SourceScheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		Cache:   cache.Options{DefaultNamespaces: map[string]cache.Config{controlPlaneNamespace: {}}},
		// Several tests start this controller.
		Controller: controllerconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	Expect(err).NotTo(HaveOccurred())

	shoot, err := cluster.New(restConfig, func(options *cluster.Options) {
		options.Scheme = resourcemanagerclient.TargetScheme
		options.Cache.DefaultNamespaces = map[string]cache.Config{}
		for _, namespace := range targetNamespaces {
			options.Cache.DefaultNamespaces[namespace] = cache.Config{}
		}
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(mgr.Add(shoot)).To(Succeed())

	// gardenlet sets the same period. With a shorter one, a test could pass only because of the next sync.
	config := resourcemanagerconfigv1alpha1.ManagedResourceControllerConfig{SyncPeriod: &metav1.Duration{Duration: time.Hour}}
	resourcemanagerconfigv1alpha1.SetDefaults_ManagedResourceControllerConfig(&config)
	Expect((&managedresource.Reconciler{
		Config:                        config,
		ClassFilter:                   resourcemanagerpredicate.NewClassFilter(resourcemanagerconfigv1alpha1.DefaultResourceClass),
		ClusterID:                     seedID,
		GarbageCollectorActivated:     true,
		RequeueAfterOnDeletionPending: ptr.To(500 * time.Millisecond),
	}).AddToManager(mgr, mgr, shoot)).To(Succeed())

	return runInBackground(func(ctx context.Context) {
		Expect(mgr.Start(ctx)).To(Succeed())
	})
}

// startMissingControllers does what kube-controller-manager would do for a deletion, because an API server alone
// doesn't finish it. It stops after the test.
func startMissingControllers(c client.Client) {
	runInBackground(func(ctx context.Context) {
		wait.UntilWithContext(ctx, func(ctx context.Context) {
			if err := finishDeletions(ctx, c); err != nil && ctx.Err() == nil {
				logf.Log.Error(err, "Can't finish deletions, trying again")
			}
		}, 100*time.Millisecond)
	})
}

// finishDeletions does one step for the operator's namespace:
//   - The garbage collector lets workloads go that are deleted in the foreground. They have no pods here.
//   - The namespace controller lets a namespace go after its content. The resource manager deletes all of it itself, so
//     this only waits for the workloads, because their finalizers can't be removed anymore without the namespace.
func finishDeletions(ctx context.Context, c client.Client) error {
	workloads := 0
	for _, list := range []client.ObjectList{&appsv1.DeploymentList{}, &appsv1.DaemonSetList{}} {
		if err := c.List(ctx, list, client.InNamespace(constants.OperatorNamespace)); err != nil {
			return err
		}
		if err := meta.EachListItem(list, func(item runtime.Object) error {
			workloads++
			workload := item.(client.Object)
			if !controllerutil.ContainsFinalizer(workload, metav1.FinalizerDeleteDependents) {
				return nil
			}
			return controllerutils.RemoveFinalizers(ctx, c, workload, metav1.FinalizerDeleteDependents)
		}); err != nil {
			return err
		}
	}

	namespace := &corev1.Namespace{}
	if err := c.Get(ctx, client.ObjectKey{Name: constants.OperatorNamespace}, namespace); err != nil {
		return client.IgnoreNotFound(err)
	}
	if namespace.DeletionTimestamp == nil || workloads > 0 {
		return nil
	}
	return client.IgnoreNotFound(kubernetesclient.NewNamespaceFinalizer().Finalize(ctx, c, namespace))
}

// runInBackground runs the function until the returned function is called, at the latest after the test. The latter
// waits until the function has returned, because an API server doesn't stop while somebody watches objects.
func runInBackground(run func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer GinkgoRecover()
		defer close(done)
		run(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	DeferCleanup(stop)
	return stop
}
