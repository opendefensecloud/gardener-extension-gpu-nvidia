// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package chart_test

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	operatorv1alpha1 "github.com/gardener/gardener/pkg/apis/operator/v1alpha1"
	"github.com/gardener/gardener/pkg/client/kubernetes"
	"github.com/gardener/gardener/pkg/extensions"
	healthutils "github.com/gardener/gardener/pkg/resourcemanager/controller/health/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/version"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	vpaautoscalingv1 "k8s.io/autoscaler/vertical-pod-autoscaler/pkg/apis/autoscaling.k8s.io/v1"
	podsecurityadmissionapi "k8s.io/pod-security-admission/api"
	"k8s.io/pod-security-admission/policy"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/cmd/gardener-extension-gpu-nvidia/app"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpupool"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const namespace = "extension-gpu-nvidia-abcde"

type values = map[string]any

var _ = Describe("The chart", func() {
	Describe("the oldest supported gardenlet", func() {
		oldest := gardenerVersion()

		// Gardener's version skew policy: no extension may use a newer version of the extensions library than the gardenlet.
		It("has the version of Gardener that we build against", func() {
			_, err := render(values{"gardener": values{"version": "v1.0.0"}})
			Expect(err).To(MatchError(ContainSubstring("needs Gardener v" + oldest.String() + " or newer")))
		})

		DescribeTable("accepts", func(version string) {
			objects, err := render(values{"gardener": values{"version": version}})
			Expect(err).NotTo(HaveOccurred())
			Expect(objects).NotTo(BeEmpty())
		},
			Entry("the oldest one", "v"+oldest.String()),
			Entry("a newer patch", fmt.Sprintf("v1.%d.%d", oldest.Minor(), oldest.Patch()+1)),
			Entry("a development version", fmt.Sprintf("v1.%d.0-dev-abc123", oldest.Minor()+1)),
			Entry("no version, as in helm lint", ""),
		)

		DescribeTable("rejects", func(version string) {
			_, err := render(values{"gardener": values{"version": version}})
			Expect(err).To(MatchError(And(ContainSubstring("needs Gardener v"+oldest.String()+" or newer"), ContainSubstring(version))))
		},
			Entry("a patch of the last minor version", fmt.Sprintf("v1.%d.99", oldest.Minor()-1)),
			Entry("a development version from before the release", "v"+oldest.String()+"-dev-abc123"),
			Entry("a version with a smaller minor that has fewer digits", "v1.99.0"),
		)
	})

	Describe("the Deployment", func() {
		It("runs the image with the tag and the digest from the values", func() {
			tag := "v0.1.0@sha256:" + strings.Repeat("0123456789abcdef", 4)
			container := containerOf(mustRender(values{"image": values{"tag": tag, "pullPolicy": "Always"}}))
			Expect(container.Image).To(Equal("ghcr.io/opendefensecloud/gardener-extension-gpu-nvidia:" + tag))
			Expect(container.ImagePullPolicy).To(Equal(corev1.PullAlways))

			container = containerOf(mustRender(values{"image": values{"repository": "registry.example.com/gpu", "tag": "v1"}}))
			Expect(container.Image).To(Equal("registry.example.com/gpu:v1"))
		})

		It("is left out of Gardener's health check, so that an outage doesn't block all shoots of the seed", func() {
			// This one has no status, so none of its pods is ready.
			deployment := find[*appsv1.Deployment](mustRender(nil))
			_, err := healthutils.CheckHealth(deployment)
			Expect(err).NotTo(HaveOccurred())

			// Without this, the test wouldn't show that it is the annotation that makes the difference.
			delete(deployment.Annotations, "resources.gardener.cloud/skip-health-check")
			_, err = healthutils.CheckHealth(deployment)
			Expect(err).To(HaveOccurred())
		})

		It("has no more rights than it needs", func() {
			deployment := find[*appsv1.Deployment](mustRender(nil))
			container := containerOf(mustRender(nil))
			Expect(deployment.Spec.Template.Spec.SecurityContext.RunAsNonRoot).To(HaveValue(BeTrue()))
			Expect(deployment.Spec.Template.Spec.SecurityContext.SeccompProfile.Type).To(Equal(corev1.SeccompProfileTypeRuntimeDefault))
			Expect(container.SecurityContext.ReadOnlyRootFilesystem).To(HaveValue(BeTrue()))
			Expect(container.SecurityContext.AllowPrivilegeEscalation).To(HaveValue(BeFalse()))
			Expect(container.SecurityContext.Capabilities.Drop).To(ConsistOf(corev1.Capability("ALL")))
			Expect(container.SecurityContext.Capabilities.Add).To(BeEmpty())
		})

		It("meets the level that example/extension.yaml enforces for its namespace", func() {
			level := extensionExample().Annotations["security.gardener.cloud/pod-security-enforce"]
			Expect(level).To(Equal("restricted"))

			evaluator, err := policy.NewEvaluator(policy.DefaultChecks(), nil)
			Expect(err).NotTo(HaveOccurred())
			pod := find[*appsv1.Deployment](mustRender(nil)).Spec.Template
			result := policy.AggregateCheckResults(evaluator.EvaluatePod(
				podsecurityadmissionapi.LevelVersion{Level: podsecurityadmissionapi.Level(level), Version: podsecurityadmissionapi.LatestVersion()},
				&pod.ObjectMeta, &pod.Spec,
			))
			Expect(result.Allowed).To(BeTrue(), result.ForbiddenDetail())
		})

		It("only has flags that the command knows, and passes the values on", func() {
			flags := flagsOf(mustRender(nil))
			Expect(value(flags, "gpu-node-deadline")).To(Equal("15m0s"))
			Expect(value(flags, "log-level")).To(Equal("info"))
			Expect(value(flags, "max-concurrent-reconciles")).To(Equal("5"))
			Expect(value(flags, "heartbeat-renew-interval-seconds")).To(Equal("30"))

			flags = flagsOf(mustRender(values{
				"gpuNodeDeadline": "1m",
				"logLevel":        "debug",
				"controllers":     values{"concurrentSyncs": 7, "heartbeat": values{"renewIntervalSeconds": 10}},
			}))
			Expect(value(flags, "gpu-node-deadline")).To(Equal("1m0s"))
			Expect(value(flags, "log-level")).To(Equal("debug"))
			Expect(value(flags, "max-concurrent-reconciles")).To(Equal("7"))
			Expect(value(flags, "heartbeat-renew-interval-seconds")).To(Equal("10"))
		})

		It("keeps the Leases and the certificate in its own namespace", func() {
			flags := flagsOf(mustRender(nil))
			Expect(value(flags, "leader-election")).To(Equal("true"))
			Expect(value(flags, "leader-election-namespace")).To(Equal(namespace))
			Expect(value(flags, "heartbeat-namespace")).To(Equal(namespace))
			Expect(value(flags, "webhook-config-namespace")).To(Equal(namespace))
		})

		It("can write the certificate of the webhook, although its file system is read-only", func() {
			objects := mustRender(nil)
			mounts := containerOf(objects).VolumeMounts
			Expect(mounts).To(HaveLen(1))
			Expect(mounts[0].MountPath).To(Equal(value(flagsOf(objects), "webhook-config-cert-dir")))
			Expect(mounts[0].ReadOnly).To(BeFalse())
			volumes := find[*appsv1.Deployment](objects).Spec.Template.Spec.Volumes
			Expect(volumes).To(HaveLen(1))
			Expect(volumes[0].Name).To(Equal(mounts[0].Name))
			Expect(volumes[0].EmptyDir).NotTo(BeNil())
		})

		It("has probes on the port of the health checks", func() {
			objects := mustRender(nil)
			container := containerOf(objects)
			bindAddress := value(flagsOf(objects), "health-bind-address")
			for probePath, probe := range map[string]*corev1.Probe{"/healthz": container.LivenessProbe, "/readyz": container.ReadinessProbe} {
				Expect(probe).NotTo(BeNil(), probePath)
				Expect(probe.HTTPGet.Path).To(Equal(probePath))
				Expect(":" + probe.HTTPGet.Port.String()).To(Equal(bindAddress))
			}
		})

		It("reaches DNS and the API servers of the seed and the shoots, but not the internet", func() {
			labels := find[*appsv1.Deployment](mustRender(nil)).Spec.Template.Labels
			Expect(labels).To(HaveKeyWithValue("networking.gardener.cloud/to-dns", "allowed"))
			Expect(labels).To(HaveKeyWithValue("networking.gardener.cloud/to-runtime-apiserver", "allowed"))
			Expect(labels).To(HaveKeyWithValue("networking.resources.gardener.cloud/to-all-shoots-kube-apiserver-tcp-443", "allowed"))
			Expect(labels).NotTo(HaveKey("networking.gardener.cloud/to-public-networks"))
		})

		It("has two replicas by default, and Gardener's high availability webhook keeps the number from the values", func() {
			deployment := find[*appsv1.Deployment](mustRender(nil))
			Expect(deployment.Spec.Replicas).To(HaveValue(BeEquivalentTo(2)))
			Expect(deployment.Labels).To(HaveKeyWithValue("high-availability-config.resources.gardener.cloud/type", "server"))
			Expect(deployment.Annotations).To(HaveKeyWithValue("high-availability-config.resources.gardener.cloud/replicas", "2"))

			deployment = find[*appsv1.Deployment](mustRender(values{"replicaCount": 1}))
			Expect(deployment.Spec.Replicas).To(HaveValue(BeEquivalentTo(1)))
			Expect(deployment.Annotations).To(HaveKeyWithValue("high-availability-config.resources.gardener.cloud/replicas", "1"))
		})

		It("takes the resources from the values", func() {
			Expect(containerOf(mustRender(nil)).Resources.Requests).To(And(HaveKey(corev1.ResourceCPU), HaveKey(corev1.ResourceMemory)))

			resources := containerOf(mustRender(values{"resources": values{"requests": values{"memory": "1Gi"}}})).Resources
			Expect(resources.Requests[corev1.ResourceMemory]).To(Equal(resource.MustParse("1Gi")))
		})
	})

	Describe("the Service", func() {
		It("has the name that Gardener's library puts into the webhook configuration", func() {
			Expect(find[*corev1.Service](mustRender(nil)).Name).To(Equal("gardener-extension-" + constants.ExtensionType))
		})

		It("leads to the webhook", func() {
			objects := mustRender(values{"webhookConfig": values{"servicePort": 444, "serverPort": 10444}})
			service, flags := find[*corev1.Service](objects), flagsOf(objects)
			Expect(service.Spec.Ports).To(HaveLen(1))
			Expect(value(flags, "webhook-config-service-port")).To(Equal("444"))
			Expect(service.Spec.Ports[0].Port).To(BeEquivalentTo(444))
			Expect(value(flags, "webhook-config-server-port")).To(Equal("10444"))
			Expect(service.Spec.Ports[0].TargetPort.IntValue()).To(Equal(10444))
			Expect(service.Annotations["networking.resources.gardener.cloud/from-world-to-ports"]).To(MatchJSON(`[{"protocol":"TCP","port":10444}]`))

			deployment := find[*appsv1.Deployment](objects)
			Expect(service.Spec.Selector).To(Equal(deployment.Spec.Selector.MatchLabels))
			for key, value := range service.Spec.Selector {
				Expect(deployment.Spec.Template.Labels).To(HaveKeyWithValue(key, value))
			}
		})
	})

	Describe("the access rights", func() {
		It("are exactly what the extension needs", func() {
			// target is a resource with its API group in front. Without a name, it stands for all objects.
			type target struct{ resource, name string }
			verbs := func(rules []rbacv1.PolicyRule) map[target][]string {
				found := map[target][]string{}
				for _, rule := range rules {
					names := rule.ResourceNames
					if len(names) == 0 {
						names = []string{""}
					}
					for _, group := range rule.APIGroups {
						for _, resource := range rule.Resources {
							for _, name := range names {
								key := target{group + "/" + resource, name}
								found[key] = append(found[key], rule.Verbs...)
								slices.Sort(found[key])
							}
						}
					}
				}
				return found
			}

			objects := mustRender(nil)
			Expect(verbs(find[*rbacv1.ClusterRole](objects).Rules)).To(Equal(map[target][]string{
				{"extensions.gardener.cloud/clusters", ""}:                               {"list", "watch"},
				{"extensions.gardener.cloud/extensions", ""}:                             {"list", "watch"},
				{"extensions.gardener.cloud/extensions", constants.ExtensionType}:        {"patch"},
				{"extensions.gardener.cloud/extensions/status", constants.ExtensionType}: {"patch", "update"},
				{"/namespaces", ""}: {"list", "watch"},
				{"resources.gardener.cloud/managedresources", ""}:                            {"create"},
				{"resources.gardener.cloud/managedresources", constants.ManagedResourceName}: {"delete", "get", "patch", "update"},
				{"/secrets", ""}: {"create", "delete", "get", "patch", "update"},
				{"apps/deployments", v1beta1constants.DeploymentNameGardenerResourceManager}:            {"get"},
				{"admissionregistration.k8s.io/mutatingwebhookconfigurations", ""}:                      {"create"},
				{"admissionregistration.k8s.io/mutatingwebhookconfigurations", constants.ExtensionName}: {"get", "patch"},
			}))
			Expect(verbs(find[*rbacv1.Role](objects).Rules)).To(Equal(map[target][]string{
				{"/secrets", ""}:                   {"create", "delete", "get", "list", "patch"},
				{"/events", ""}:                    {"create", "patch"},
				{"coordination.k8s.io/leases", ""}: {"create"},
				{"coordination.k8s.io/leases", constants.ExtensionName + "-leader-election"}: {"get", "update"},
				{"coordination.k8s.io/leases", extensions.HeartBeatResourceName}:             {"get", "patch"},
			}))
		})

		It("have no wildcards", func() {
			objects := mustRender(nil)
			for _, rule := range slices.Concat(find[*rbacv1.ClusterRole](objects).Rules, find[*rbacv1.Role](objects).Rules) {
				for _, entries := range [][]string{rule.Verbs, rule.APIGroups, rule.Resources, rule.ResourceNames} {
					for _, entry := range entries {
						Expect(entry).NotTo(ContainSubstring("*"), "%v", rule)
					}
				}
				Expect(rule.NonResourceURLs).To(BeEmpty())
			}
		})

		It("only allow to get Deployments, and only the one of the resource manager", func() {
			var found []rbacv1.PolicyRule
			for _, rule := range find[*rbacv1.ClusterRole](mustRender(nil)).Rules {
				if slices.Contains(rule.Resources, "deployments") {
					found = append(found, rule)
				}
			}
			Expect(found).To(ConsistOf(rbacv1.PolicyRule{
				APIGroups:     []string{"apps"},
				Resources:     []string{"deployments"},
				ResourceNames: []string{"gardener-resource-manager"},
				Verbs:         []string{"get"},
			}))
		})

		It("don't allow to list the Secrets of the seed", func() {
			for _, rule := range find[*rbacv1.ClusterRole](mustRender(nil)).Rules {
				if slices.Contains(rule.Resources, "secrets") {
					Expect(rule.Verbs).NotTo(ContainElement(BeElementOf("list", "watch")))
				}
			}
		})

		It("cover the Leases that the command uses, and only in its own namespace", func() {
			objects := mustRender(nil)
			for _, rule := range find[*rbacv1.ClusterRole](objects).Rules {
				Expect(rule.Resources).NotTo(ContainElement("leases"))
			}

			role := find[*rbacv1.Role](objects)
			Expect(role.Namespace).To(Equal(namespace))
			allows := func(name string, verb string) bool {
				return slices.ContainsFunc(role.Rules, func(rule rbacv1.PolicyRule) bool {
					return slices.Contains(rule.Resources, "leases") && slices.Contains(rule.Verbs, verb) &&
						(len(rule.ResourceNames) == 0 || slices.Contains(rule.ResourceNames, name))
				})
			}
			leaderElection := value(flagsOf(objects), "leader-election-id")
			for _, verb := range []string{"create", "get", "update"} {
				Expect(allows(leaderElection, verb)).To(BeTrue(), verb)
			}
			for _, verb := range []string{"create", "get", "patch"} {
				Expect(allows("gardener-extension-heartbeat", verb)).To(BeTrue(), verb)
			}
		})

		It("belong to the ServiceAccount of the pod", func() {
			objects := mustRender(nil)
			account := find[*corev1.ServiceAccount](objects)
			Expect(find[*appsv1.Deployment](objects).Spec.Template.Spec.ServiceAccountName).To(Equal(account.Name))

			subject := rbacv1.Subject{Kind: "ServiceAccount", Name: account.Name, Namespace: namespace}
			clusterRoleBinding := find[*rbacv1.ClusterRoleBinding](objects)
			Expect(clusterRoleBinding.Subjects).To(ConsistOf(subject))
			Expect(clusterRoleBinding.RoleRef).To(Equal(rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: find[*rbacv1.ClusterRole](objects).Name}))
			roleBinding := find[*rbacv1.RoleBinding](objects)
			Expect(roleBinding.Subjects).To(ConsistOf(subject))
			Expect(roleBinding.RoleRef).To(Equal(rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: find[*rbacv1.Role](objects).Name}))
		})
	})

	It("puts everything that has a namespace into the one of the release", func() {
		for _, object := range mustRender(nil) {
			switch object.(type) {
			case *rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding:
				Expect(object.GetNamespace()).To(BeEmpty())
			default:
				Expect(object.GetNamespace()).To(Equal(namespace), "%T %s", object, object.GetName())
			}
		}
	})

	It("has a VerticalPodAutoscaler that can be switched off", func() {
		objects := mustRender(nil)
		vpa := find[*vpaautoscalingv1.VerticalPodAutoscaler](objects)
		Expect(vpa.Spec.TargetRef.Name).To(Equal(find[*appsv1.Deployment](objects).Name))
		Expect(vpa.Spec.ResourcePolicy.ContainerPolicies[0].ContainerName).To(Equal(containerOf(objects).Name))

		for _, object := range mustRender(values{"vpa": values{"enabled": false}}) {
			Expect(object).NotTo(BeAssignableToTypeOf(vpa))
		}
	})
})

var _ = Describe("The examples", func() {
	It("register the extension with Gardener, without switching it on for all shoots", func() {
		extension := extensionExample()
		Expect(extension.APIVersion).To(Equal("operator.gardener.cloud/v1alpha1"))
		Expect(extension.Kind).To(Equal("Extension"))

		Expect(extension.Spec.Deployment.ExtensionDeployment.Helm.OCIRepository.GetURL()).To(Equal("ghcr.io/opendefensecloud/charts/gardener-extension-gpu-nvidia:v0.2.0"))
		Expect(extension.Spec.Resources).To(ConsistOf(gardencorev1beta1.ControllerResource{Kind: "Extension", Type: constants.ExtensionType}))
	})

	It("have a Shoot with a GPU pool that this version has a driver for", func() {
		shoot := &gardencorev1beta1.Shoot{}
		readExample("shoot.yaml", shoot)
		Expect(shoot.APIVersion).To(Equal("core.gardener.cloud/v1beta1"))
		Expect(shoot.Kind).To(Equal("Shoot"))
		Expect(shoot.Spec.Extensions).To(ConsistOf(gardencorev1beta1.Extension{Type: constants.ExtensionType}))

		Expect(shoot.Spec.Provider.Workers).To(HaveLen(1))
		pools, err := gpupool.Detect(&extensionscontroller.Cluster{
			Shoot: shoot,
			CloudProfile: &gardencorev1beta1.CloudProfile{Spec: gardencorev1beta1.CloudProfileSpec{MachineTypes: []gardencorev1beta1.MachineType{
				{Name: shoot.Spec.Provider.Workers[0].Machine.Type, GPU: resource.MustParse("1")},
			}}},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(pools.Supported).To(HaveLen(1))
		Expect(osversions.Listed(pools.Supported[0].ImageVersion)).To(BeTrue())
	})
})

// render renders the chart as gardenlet does. The error is the one of the chart, everything else fails the test.
func render(overrides values) ([]client.Object, error) {
	GinkgoHelper()

	chart, err := loader.LoadDir(".")
	Expect(err).NotTo(HaveOccurred())
	// gardenlet passes the values as JSON, which changes the types of numbers.
	raw, err := json.Marshal(overrides)
	Expect(err).NotTo(HaveOccurred())
	parsed, err := common.ReadValues(raw)
	Expect(err).NotTo(HaveOccurred())
	toRender, err := util.ToRenderValues(chart, parsed, common.ReleaseOptions{Name: "gpu-nvidia", Namespace: namespace, Revision: 1, IsInstall: true}, nil)
	Expect(err).NotTo(HaveOccurred())
	files, err := engine.Render(chart, toRender)
	if err != nil {
		return nil, err
	}

	decoder := serializer.NewCodecFactory(kubernetes.SeedScheme, serializer.EnableStrict).UniversalDeserializer()
	var objects []client.Object
	for name, content := range files {
		if path.Ext(name) != ".yaml" {
			continue
		}
		documents := utilyaml.NewDocumentDecoder(io.NopCloser(strings.NewReader(content)))
		for {
			document := make([]byte, len(content)+1)
			n, err := documents.Read(document)
			if err == io.EOF {
				break
			}
			Expect(err).NotTo(HaveOccurred(), name)
			if parsed, err := yaml.YAMLToJSON(document[:n]); err == nil && string(parsed) == "null" {
				continue
			}
			object, _, err := decoder.Decode(document[:n], nil, nil)
			Expect(err).NotTo(HaveOccurred(), name)
			objects = append(objects, object.(client.Object))
		}
	}
	return objects, nil
}

func mustRender(overrides values) []client.Object {
	GinkgoHelper()
	objects, err := render(overrides)
	Expect(err).NotTo(HaveOccurred())
	return objects
}

// find returns the only object of this type.
func find[T client.Object](objects []client.Object) T {
	GinkgoHelper()
	var found []T
	for _, object := range objects {
		if typed, ok := object.(T); ok {
			found = append(found, typed)
		}
	}
	Expect(found).To(HaveLen(1), "%T", *new(T))
	return found[0]
}

func containerOf(objects []client.Object) corev1.Container {
	GinkgoHelper()
	containers := find[*appsv1.Deployment](objects).Spec.Template.Spec.Containers
	Expect(containers).To(HaveLen(1))
	return containers[0]
}

// flagsOf parses the arguments of the container like the command would. It doesn't run the command.
func flagsOf(objects []client.Object) *cobra.Command {
	GinkgoHelper()
	container := containerOf(objects)
	Expect(container.Command).To(BeEmpty(), "the image has an entrypoint")
	cmd := app.NewCommand()
	for _, arg := range container.Args {
		name, _, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		Expect(arg).To(HavePrefix("--"))
		Expect(hasValue).To(BeTrue(), arg)
		Expect(cmd.Flags().Lookup(name)).NotTo(BeNil(), "the command doesn't know "+arg)
	}
	Expect(cmd.ParseFlags(container.Args)).To(Succeed())
	return cmd
}

func value(cmd *cobra.Command, flag string) string {
	GinkgoHelper()
	found := cmd.Flags().Lookup(flag)
	Expect(found).NotTo(BeNil(), flag)
	return found.Value.String()
}

func extensionExample() *operatorv1alpha1.Extension {
	GinkgoHelper()
	extension := &operatorv1alpha1.Extension{}
	readExample("extension.yaml", extension)
	return extension
}

func readExample(name string, into client.Object) {
	GinkgoHelper()
	data, err := os.ReadFile(path.Join("..", "..", "example", name))
	Expect(err).NotTo(HaveOccurred())
	Expect(yaml.UnmarshalStrict(data, into)).To(Succeed())
}

// gardenerVersion returns the version of Gardener in go.mod.
func gardenerVersion() *version.Version {
	goMod, err := os.ReadFile("../../go.mod")
	if err != nil {
		panic(err)
	}
	match := regexp.MustCompile(`(?m)^\tgithub\.com/gardener/gardener (v\S+)$`).FindSubmatch(goMod)
	if match == nil {
		panic("go.mod has no version of Gardener")
	}
	return version.MustParseSemantic(string(match[1]))
}
