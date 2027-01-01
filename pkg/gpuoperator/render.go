// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package gpuoperator renders NVIDIA's GPU Operator for a shoot.
//
// The chart archive is the original from https://helm.ngc.nvidia.com/nvidia. To update it, replace the file and its
// name in this package, take the new digest for the test from the index of that repository, and run
// "go test ./pkg/gpuoperator -update".
package gpuoperator

import (
	"bytes"
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/gardener/gardener/extensions/pkg/util"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	"github.com/gardener/gardener/pkg/client/kubernetes"
	kubernetesutils "github.com/gardener/gardener/pkg/utils/kubernetes"
	"github.com/gardener/gardener/pkg/utils/managedresources"
	helmloader "helm.sh/helm/v4/pkg/chart/v2/loader"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	podsecurityadmissionapi "k8s.io/pod-security-admission/api"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

//go:embed gpu-operator-v26.7.3.tgz
var archive []byte

// Config is what differs between shoots.
type Config struct {
	// KubernetesVersion is the version of the shoot.
	KubernetesVersion string
	// SystemTolerations are the tolerations of the operator, the NFD master and the NFD garbage collector. Their order
	// doesn't matter.
	SystemTolerations []corev1.Toleration
	// ExtraValues are chart values that are merged last. Only tests set them.
	ExtraValues map[string]any
}

// Objects returns everything that gets installed: the namespace, the CRDs and the objects of the chart. The result is
// always the same for the same Config.
func Objects(cfg Config) ([]*unstructured.Unstructured, error) {
	renderer, err := util.NewChartRendererForShoot(cfg.KubernetesVersion)
	if err != nil {
		return nil, fmt.Errorf("can't render the GPU Operator for Kubernetes %q: %w", cfg.KubernetesVersion, err)
	}
	// This leaves out Helm hooks and the crds directories.
	chart, err := renderer.RenderArchive(archive, constants.OperatorNamespace, constants.OperatorNamespace, values(cfg))
	if err != nil {
		return nil, fmt.Errorf("can't render the GPU Operator: %w", err)
	}
	chartObjects, err := parse(chart.Manifest())
	if err != nil {
		return nil, fmt.Errorf("can't read the rendered GPU Operator: %w", err)
	}
	crds, err := embeddedCRDs()
	if err != nil {
		return nil, err
	}

	objects := []*unstructured.Unstructured{namespace()}
	for _, crd := range crds {
		objects = append(objects, crd.DeepCopy())
	}
	return append(objects, chartObjects...), nil
}

// SecretData returns the objects as the content of a ManagedResource's Secret.
func SecretData(cfg Config) (map[string][]byte, error) {
	objects, err := Objects(cfg)
	if err != nil {
		return nil, err
	}
	registry := managedresources.NewRegistry(kubernetes.ShootScheme, kubernetes.ShootCodec, kubernetes.ShootSerializer)
	for i, object := range objects {
		data, err := yaml.Marshal(object.Object)
		if err != nil {
			return nil, fmt.Errorf("can't serialize the %s %s: %w", object.GetKind(), object.GetName(), err)
		}
		// The registry sorts by name. The number keeps the order of Objects.
		registry.AddSerialized(fmt.Sprintf("%03d.yaml", i), data)
	}
	return registry.SerializedObjects()
}

// CRDNames returns the sorted names of the CRDs that get installed.
func CRDNames() []string {
	crds, err := embeddedCRDs()
	if err != nil {
		panic(err) // The unit tests ensure that the embedded archive can be read.
	}
	names := make([]string, 0, len(crds))
	for _, crd := range crds {
		names = append(names, crd.GetName())
	}
	return names
}

// embeddedCRDs returns the CRDs of the chart and its subchart, sorted by name. They are shared, so don't change them.
//
// They stay in the shoot when the ManagedResource is deleted, because deleting a CRD deletes all its objects, including
// those of the shoot's user.
var embeddedCRDs = sync.OnceValues(func() ([]*unstructured.Unstructured, error) {
	chart, err := helmloader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("can't load the chart of the GPU Operator: %w", err)
	}
	var crds []*unstructured.Unstructured
	for _, file := range chart.CRDObjects() {
		objects, err := parse(file.File.Data)
		if err != nil {
			return nil, fmt.Errorf("can't read %s: %w", file.Filename, err)
		}
		crds = append(crds, objects...)
	}
	for _, crd := range crds {
		kubernetesutils.SetMetaDataAnnotation(crd, resourcesv1alpha1.KeepObject, "true")
	}
	slices.SortFunc(crds, func(a, b *unstructured.Unstructured) int { return cmp.Compare(a.GetName(), b.GetName()) })
	return crds, nil
})

// namespace returns the namespace of the operator. Its pods need privileged access to the nodes.
func namespace() *unstructured.Unstructured {
	namespace := &unstructured.Unstructured{}
	namespace.SetAPIVersion("v1")
	namespace.SetKind("Namespace")
	namespace.SetName(constants.OperatorNamespace)
	namespace.SetLabels(map[string]string{
		podsecurityadmissionapi.EnforceLevelLabel: string(podsecurityadmissionapi.LevelPrivileged),
		podsecurityadmissionapi.AuditLevelLabel:   string(podsecurityadmissionapi.LevelPrivileged),
		podsecurityadmissionapi.WarnLevelLabel:    string(podsecurityadmissionapi.LevelPrivileged),
	})
	return namespace
}

// parse reads YAML documents and skips empty ones.
func parse(manifests []byte) ([]*unstructured.Unstructured, error) {
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifests), 1024)
	var objects []*unstructured.Unstructured
	for {
		object := &unstructured.Unstructured{}
		if err := decoder.Decode(object); errors.Is(err, io.EOF) {
			return objects, nil
		} else if err != nil {
			return nil, err
		}
		if len(object.Object) > 0 {
			objects = append(objects, object)
		}
	}
}
