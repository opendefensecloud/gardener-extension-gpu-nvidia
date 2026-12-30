// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"net/http"
	"net/http/httptest"
	"time"

	extensionscmdcontroller "github.com/gardener/gardener/extensions/pkg/controller/cmd"
	extensionsheartbeatcontroller "github.com/gardener/gardener/extensions/pkg/controller/heartbeat"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/utils/test"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/pflag"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	controllerconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/healthcheck"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
)

var _ = Describe("The options", func() {
	var opts *options

	// complete parses the flags like the command does. It must never read a kubeconfig of the machine that it runs on.
	complete := func(args ...string) error {
		DeferCleanup(test.WithVars(
			&extensionscmdcontroller.Getenv, func(string) string { return "" },
			&extensionscmdcontroller.InClusterConfig, func() (*rest.Config, error) { return &rest.Config{}, nil },
		))
		opts = newOptions()
		flags := pflag.NewFlagSet("", pflag.ContinueOnError)
		opts.optionAggregator.AddFlags(flags)
		Expect(flags.Parse(args)).To(Succeed())
		return opts.optionAggregator.Complete()
	}

	DescribeTable("reject a deadline that would report every new GPU node at once", func(deadline string) {
		Expect(complete("--gpu-node-deadline=" + deadline)).To(MatchError(ContainSubstring("--gpu-node-deadline must be greater than 0")))
	},
		Entry("zero", "0s"),
		Entry("negative", "-15m"),
	)

	It("create a manager that knows every type without a client cache", func() {
		Expect(complete("--leader-election=false", "--metrics-bind-address=0", "--health-bind-address=0")).To(Succeed())

		// These are the options that the command uses. The real client looks up the kind of each type, and fails if the
		// scheme doesn't know it. It doesn't connect to the API server for that.
		_, err := manager.New(&rest.Config{Host: "http://127.0.0.1:1"}, opts.completedManagerOptions())
		Expect(err).NotTo(HaveOccurred())
	})

	It("reach the controllers, the webhook and the checks", func(ctx SpecContext) {
		DeferCleanup(test.WithVars(
			&lifecycle.DefaultAddOptions, lifecycle.DefaultAddOptions,
			&healthcheck.DefaultAddOptions, healthcheck.DefaultAddOptions,
			&extensionsheartbeatcontroller.DefaultAddOptions, extensionsheartbeatcontroller.DefaultAddOptions,
		))
		Expect(complete(
			"--gpu-node-deadline=1m",
			"--max-concurrent-reconciles=7",
			"--ignore-operation-annotation",
			"--heartbeat-namespace=extension-gpu",
			// Without --webhook-config-namespace, the library writes a certificate here and doesn't ask the seed for one.
			"--webhook-config-cert-dir="+GinkgoT().TempDir(),
		)).To(Succeed())

		// Nothing here talks to an API server, and the manager is never started.
		mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{appsv1.SchemeGroupVersion})
		mapper.Add(appsv1.SchemeGroupVersion.WithKind("Deployment"), meta.RESTScopeNamespace)
		managerOptions := opts.completedManagerOptions()
		seed := fake.NewClientBuilder().WithScheme(managerOptions.Scheme).WithRESTMapper(mapper).Build()
		managerOptions.LeaderElection = false
		managerOptions.HealthProbeBindAddress = "0"
		managerOptions.Metrics = metricsserver.Options{BindAddress: "0"}
		managerOptions.Controller = controllerconfig.Controller{SkipNameValidation: ptr.To(true)}
		managerOptions.MapperProvider = func(*rest.Config, *http.Client) (meta.RESTMapper, error) { return mapper, nil }
		var clientOptions client.Options
		managerOptions.NewClient = func(_ *rest.Config, options client.Options) (client.Client, error) {
			clientOptions = options
			return seed, nil
		}
		managerOptions.NewCache = func(*rest.Config, cache.Options) (cache.Cache, error) {
			return &informertest.FakeInformers{Scheme: managerOptions.Scheme}, nil
		}
		inner, err := manager.New(&rest.Config{}, managerOptions)
		Expect(err).NotTo(HaveOccurred())
		mgr := &recordingManager{Manager: inner}

		// The chart doesn't allow to list and watch these.
		Expect(clientOptions.Cache.DisableFor).To(ConsistOf(
			BeAssignableToTypeOf(&corev1.Secret{}),
			BeAssignableToTypeOf(&appsv1.Deployment{}),
			BeAssignableToTypeOf(&resourcesv1alpha1.ManagedResource{}),
			BeAssignableToTypeOf(&coordinationv1.Lease{}),
			BeAssignableToTypeOf(&admissionregistrationv1.MutatingWebhookConfiguration{}),
		))

		Expect(opts.addToManager(ctx, mgr)).To(Succeed())

		Expect(lifecycle.DefaultAddOptions.ControllerOptions.MaxConcurrentReconciles).To(Equal(7))
		Expect(lifecycle.DefaultAddOptions.IgnoreOperationAnnotation).To(BeTrue())
		Expect(healthcheck.DefaultAddOptions.ControllerOptions.MaxConcurrentReconciles).To(Equal(7))
		Expect(healthcheck.DefaultAddOptions.NodeDeadline).To(Equal(time.Minute))
		Expect(extensionsheartbeatcontroller.DefaultAddOptions.ExtensionName).To(Equal("gardener-extension-gpu-nvidia"))
		Expect(extensionsheartbeatcontroller.DefaultAddOptions.Namespace).To(Equal("extension-gpu"))

		_, pattern := inner.GetWebhookServer().(*webhook.DefaultServer).WebhookMux().Handler(httptest.NewRequest(http.MethodPost, "/webhooks/resource-manager", nil))
		Expect(pattern).To(Equal("/webhooks/resource-manager"))

		Expect(mgr.healthChecks).To(ConsistOf("ping"))
		Expect(mgr.readyChecks).To(ConsistOf("informer-sync", "webhook-server"))
	})
})

// recordingManager remembers the names of the checks, because a manager doesn't tell them.
type recordingManager struct {
	manager.Manager
	healthChecks, readyChecks []string
}

func (m *recordingManager) AddHealthzCheck(name string, check healthz.Checker) error {
	m.healthChecks = append(m.healthChecks, name)
	return m.Manager.AddHealthzCheck(name, check)
}

func (m *recordingManager) AddReadyzCheck(name string, check healthz.Checker) error {
	m.readyChecks = append(m.readyChecks, name)
	return m.Manager.AddReadyzCheck(name, check)
}
