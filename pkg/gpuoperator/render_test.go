// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package gpuoperator_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"io"
	"os"
	"path/filepath"

	"github.com/andybalholm/brotli"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
)

// archiveSHA256 is the digest that https://helm.ngc.nvidia.com/nvidia/index.yaml lists for the chart. Take it from there
// after an update, not from the file.
const archiveSHA256 = "a94a88628a90fac1df8d47469baf14dd352126553f30fd1ecd8e182516ae1bf6"

var update = flag.Bool("update", false, "rewrite testdata/golden.yaml")

var systemTolerations = []corev1.Toleration{
	{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "monitoring", Effect: corev1.TaintEffectNoSchedule},
	{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule},
	{Key: "slow", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptr.To[int64](3600)},
}

var _ = Describe("the chart archive", func() {
	It("is the one that NVIDIA published", func() {
		sum := sha256.Sum256(gpuoperator.Archive)
		Expect(hex.EncodeToString(sum[:])).To(Equal(archiveSHA256))
	})
})

var _ = Describe("CRDNames", func() {
	It("lists the CRDs of the operator and of Node Feature Discovery", func() {
		Expect(gpuoperator.CRDNames()).To(Equal([]string{
			"clusterpolicies.nvidia.com",
			"computedomaincliques.resource.nvidia.com",
			"computedomains.resource.nvidia.com",
			"gpuclusters.nvidia.com",
			"nodefeaturegroups.nfd.k8s-sigs.io",
			"nodefeaturerules.nfd.k8s-sigs.io",
			"nodefeatures.nfd.k8s-sigs.io",
			"nvidiadrivers.nvidia.com",
		}))
	})
})

var _ = Describe("Objects", func() {
	var (
		cfg     gpuoperator.Config
		objects []*unstructured.Unstructured
	)

	BeforeEach(func() {
		cfg = gpuoperator.Config{KubernetesVersion: "1.36.8", SystemTolerations: systemTolerations}
		objects = render(cfg)
	})

	DescribeTable("renders the same for every supported Kubernetes version", func(version string) {
		goldenFile := filepath.Join("testdata", "golden.yaml")
		if *update {
			// Always from the same version, so that the comparison below still finds differences between them.
			Expect(os.WriteFile(goldenFile, []byte(toYAML(objects)), 0o644)).To(Succeed())
		}

		cfg.KubernetesVersion = version
		objects := render(cfg)

		var crds, namespaces, others []string
		for _, object := range objects {
			switch object.GetKind() {
			case "CustomResourceDefinition":
				crds = append(crds, object.GetName())
			case "Namespace":
				namespaces = append(namespaces, object.GetName())
			default:
				others = append(others, object.GetKind()+" "+object.GetName())
			}
		}
		Expect(crds).To(Equal(gpuoperator.CRDNames()))
		Expect(namespaces).To(ConsistOf("gpu-operator"))
		Expect(others).To(HaveLen(19))

		rendered := toYAML(objects)
		for range 3 {
			Expect(toYAML(render(cfg))).To(Equal(rendered))
		}

		golden, err := os.ReadFile(goldenFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(rendered).To(Equal(string(golden)), "run \"go test ./pkg/gpuoperator -update\" and check the diff")
	},
		Entry(nil, "1.35.0"),
		Entry(nil, "1.36.8"),
		Entry(nil, "1.37.1"),
	)

	It("fails if the Kubernetes version isn't one", func() {
		_, err := gpuoperator.Objects(gpuoperator.Config{KubernetesVersion: "latest"})
		Expect(err).To(MatchError(ContainSubstring("latest")))
	})

	It("keeps the CRDs, and nothing else, when the ManagedResource is deleted", func() {
		for _, object := range objects {
			if object.GetKind() == "CustomResourceDefinition" {
				Expect(object.GetAnnotations()).To(HaveKeyWithValue("resources.gardener.cloud/keep-object", "true"), object.GetName())
			} else {
				Expect(object.GetAnnotations()).NotTo(HaveKey("resources.gardener.cloud/keep-object"), object.GetName())
			}
		}
	})

	It("has no Helm hooks", func() {
		for _, object := range objects {
			Expect(object.GetAnnotations()).NotTo(HaveKey("helm.sh/hook"), object.GetName())
		}
	})

	It("allows privileged pods in the namespace", func() {
		Expect(find(objects, "Namespace", "gpu-operator").GetLabels()).To(And(
			HaveKeyWithValue("pod-security.kubernetes.io/enforce", "privileged"),
			HaveKeyWithValue("pod-security.kubernetes.io/audit", "privileged"),
			HaveKeyWithValue("pod-security.kubernetes.io/warn", "privileged"),
		))
	})

	It("configures the ClusterPolicy", func() {
		policy := find(objects, "ClusterPolicy", "cluster-policy")

		Expect(field(policy, "spec", "driver")).To(And(
			HaveKeyWithValue("enabled", true),
			HaveKeyWithValue("usePrecompiled", true),
			HaveKeyWithValue("version", "580"),
			HaveKeyWithValue("repository", "ghcr.io/gardenlinux/gardenlinux-nvidia-installer/1.30.0"),
			HaveKeyWithValue("image", "driver"),
			HaveKeyWithValue("imagePullPolicy", "IfNotPresent"),
		))
		Expect(field(policy, "spec", "driver", "upgradePolicy", "autoUpgrade")).To(BeFalse())
		Expect(field(policy, "spec", "toolkit", "installDir")).To(Equal("/opt/nvidia"))
		Expect(field(policy, "spec", "migManager", "enabled")).To(BeFalse())
		Expect(field(policy, "spec", "psa", "enabled")).To(BeTrue())
		Expect(field(policy, "spec", "cdi", "enabled")).To(BeTrue())
		Expect(field(policy, "spec", "daemonsets", "labels")).To(HaveKeyWithValue("shoot.gardener.cloud/no-cleanup", "true"))
		Expect(field(policy, "spec", "daemonsets", "annotations")).To(HaveKeyWithValue("cluster-autoscaler.kubernetes.io/enable-ds-eviction", "false"))
	})

	It("runs the DaemonSets on nodes with any taint", func() {
		everyTaint := ConsistOf(
			Equal(map[string]any{"operator": "Exists", "effect": "NoSchedule"}),
			Equal(map[string]any{"operator": "Exists", "effect": "NoExecute"}),
		)
		Expect(field(find(objects, "ClusterPolicy", "cluster-policy"), "spec", "daemonsets", "tolerations")).To(everyTaint)

		worker := find(objects, "DaemonSet", "gpu-operator-node-feature-discovery-worker")
		Expect(field(worker, "spec", "template", "spec", "tolerations")).To(everyTaint)
	})

	It("runs the Deployments where the shoot allows system components", func() {
		deployments := deploymentsOf(objects)
		Expect(deployments).To(And(
			HaveLen(3),
			HaveKey("gpu-operator"),
			HaveKey("gpu-operator-node-feature-discovery-master"),
			HaveKey("gpu-operator-node-feature-discovery-gc"),
		))
		for name, deployment := range deployments {
			pod := deployment.Spec.Template.Spec
			Expect(pod.NodeSelector).To(HaveKeyWithValue("worker.gardener.cloud/system-components", "true"), name)
			Expect(pod.Tolerations).To(Equal(systemTolerations), name)
		}
	})

	DescribeTable("doesn't fall back to the chart's tolerations", func(tolerations []corev1.Toleration) {
		cfg.SystemTolerations = tolerations
		for name, deployment := range deploymentsOf(render(cfg)) {
			Expect(deployment.Spec.Template.Spec.Tolerations).To(BeEmpty(), name)
		}
	},
		Entry("nil", nil),
		Entry("empty", []corev1.Toleration{}),
	)

	It("doesn't depend on the order of the tolerations, and leaves the caller's slice alone", func() {
		reversed := []corev1.Toleration{systemTolerations[2], systemTolerations[1], systemTolerations[0]}
		cfg.SystemTolerations = reversed

		Expect(toYAML(render(cfg))).To(Equal(toYAML(objects)))
		Expect(reversed[0]).To(Equal(systemTolerations[2]))
	})

	It("adds our rule to the configuration of the NFD worker", func() {
		data := field(find(objects, "ConfigMap", "gpu-operator-node-feature-discovery-worker-conf"), "data", "nfd-worker.conf")
		Expect(data).To(ContainSubstring("system-os_release.VERSION_ID=0"))

		var config struct {
			Sources struct {
				PCI struct {
					DeviceLabelFields []string `json:"deviceLabelFields"`
				} `json:"pci"`
				Custom []struct {
					LabelsTemplate string `json:"labelsTemplate"`
					MatchFeatures  []any  `json:"matchFeatures"`
				} `json:"custom"`
			} `json:"sources"`
		}
		Expect(yaml.Unmarshal([]byte(data.(string)), &config)).To(Succeed())
		Expect(config.Sources.Custom).To(HaveLen(1))
		Expect(config.Sources.Custom[0].LabelsTemplate).To(Equal(
			"{{ range .system.osrelease }}feature.node.kubernetes.io/system-os_release.VERSION_ID=0\n{{ end }}\n"))
		Expect(config.Sources.Custom[0].MatchFeatures).To(ConsistOf(map[string]any{
			"feature":          "system.osrelease",
			"matchExpressions": map[string]any{"GARDENLINUX_VERSION": map[string]any{"op": "Exists"}},
		}))
		// The operator recognises a GPU node by this label, so the chart's own setting must survive.
		Expect(config.Sources.PCI.DeviceLabelFields).To(ConsistOf("vendor"))
	})

	It("lets ExtraValues win without dropping the other values", func() {
		cfg.ExtraValues = map[string]any{"driver": map[string]any{"enabled": false}}
		driver := field(find(render(cfg), "ClusterPolicy", "cluster-policy"), "spec", "driver")
		Expect(driver).To(And(HaveKeyWithValue("enabled", false), HaveKeyWithValue("version", "580")))
	})

	It("returns objects that the caller can change", func() {
		for _, object := range objects {
			object.SetAnnotations(map[string]string{"changed": "true"})
		}
		for _, object := range render(cfg) {
			Expect(object.GetAnnotations()).NotTo(HaveKey("changed"), object.GetName())
		}
	})
})

var _ = Describe("SecretData", func() {
	cfg := gpuoperator.Config{KubernetesVersion: "1.36.8", SystemTolerations: systemTolerations}

	It("holds the compressed objects under one key", func() {
		data, err := gpuoperator.SecretData(cfg)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(HaveLen(1))
		for key, compressed := range data {
			Expect(key).To(HaveSuffix(".br"))
			Expect(len(compressed)).To(BeNumerically("<", 100*1024))

			content, err := io.ReadAll(brotli.NewReader(bytes.NewReader(compressed)))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(Equal(toYAML(render(cfg))))
		}
	})

	It("fails if the Kubernetes version isn't one", func() {
		_, err := gpuoperator.SecretData(gpuoperator.Config{KubernetesVersion: "latest"})
		Expect(err).To(MatchError(ContainSubstring("latest")))
	})
})

func render(cfg gpuoperator.Config) []*unstructured.Unstructured {
	GinkgoHelper()
	objects, err := gpuoperator.Objects(cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(objects).NotTo(BeEmpty())
	return objects
}

func toYAML(objects []*unstructured.Unstructured) string {
	GinkgoHelper()
	var documents [][]byte
	for _, object := range objects {
		document, err := yaml.Marshal(object.Object)
		Expect(err).NotTo(HaveOccurred())
		documents = append(documents, document)
	}
	return string(bytes.Join(documents, []byte("---\n")))
}

func find(objects []*unstructured.Unstructured, kind, name string) *unstructured.Unstructured {
	GinkgoHelper()
	for _, object := range objects {
		if object.GetKind() == kind && object.GetName() == name {
			return object
		}
	}
	Fail("there is no " + kind + " " + name)
	return nil
}

func field(object *unstructured.Unstructured, path ...string) any {
	GinkgoHelper()
	value, found, err := unstructured.NestedFieldNoCopy(object.Object, path...)
	Expect(err).NotTo(HaveOccurred())
	Expect(found).To(BeTrue(), "%s has no field %v", object.GetName(), path)
	return value
}

func deploymentsOf(objects []*unstructured.Unstructured) map[string]*appsv1.Deployment {
	GinkgoHelper()
	deployments := map[string]*appsv1.Deployment{}
	for _, object := range objects {
		if object.GetKind() == "Deployment" {
			deployment := &appsv1.Deployment{}
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, deployment)).To(Succeed())
			deployments[deployment.Name] = deployment
		}
	}
	return deployments
}
