// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package foreign finds a GPU Operator or Node Feature Discovery (NFD) in a shoot that this extension didn't install.
//
// The shoot's gardener-resource-manager overwrites and later deletes whatever has the same name as an object of our
// ManagedResource, without asking who owns it. So this has to be checked before the installation.
package foreign

import (
	"context"
	"fmt"

	resourcesv1alpha1helper "github.com/gardener/gardener/pkg/api/resources/v1alpha1/helper"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
)

var (
	clusterPolicyKind = schema.GroupVersionKind{Group: "nvidia.com", Version: "v1", Kind: "ClusterPolicy"}
	gpuClusterKind    = schema.GroupVersionKind{Group: "nvidia.com", Version: "v1alpha1", Kind: "GPUCluster"}
	crdKind           = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}
	deploymentKind    = schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
	namespaceKind     = schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}
	runtimeClassKind  = schema.GroupVersionKind{Group: "node.k8s.io", Version: "v1", Kind: "RuntimeClass"}
)

// clusterPolicyName is the name of our ClusterPolicy.
const clusterPolicyName = "cluster-policy"

// runtimeClassNames are the RuntimeClasses that the operator creates with our settings. It overwrites existing ones, and
// makes our ClusterPolicy their owner, so they are deleted together with it.
var runtimeClassNames = []string{"nvidia", "nvidia-cdi", "nvidia-legacy"}

// listLimit is how many objects a list returns at most. The user of the shoot decides how many there are and how large
// their metadata is, and one process does this for all shoots of a seed. At most two of them are ours, so this never misses
// a foreign installation. It always leaves more names than the 20 that the health check shows, so that the check can tell
// that there are more.
const listLimit = 25

// Find returns readable names of objects that belong to another installation, sorted. If there are very many, it leaves
// some out. controlPlaneNamespace identifies our ManagedResource, and installed tells whether that exists.
//
// Once ours is installed, only a ClusterPolicy or GPUCluster that isn't ours counts. A control plane migration deletes our
// ManagedResource but keeps its objects, so ours also counts as installed if the shoot still has our namespace and our
// ClusterPolicy.
func Find(ctx context.Context, shoot client.Client, controlPlaneNamespace string, installed bool) ([]string, error) {
	s := search{
		shoot: shoot,
		owner: types.NamespacedName{Namespace: controlPlaneNamespace, Name: constants.ManagedResourceName},
		found: sets.New[string](),
	}

	// The operator doesn't support a ClusterPolicy and a GPUCluster in the same cluster, so a GPUCluster counts too.
	for _, kind := range []schema.GroupVersionKind{clusterPolicyKind, gpuClusterKind} {
		// Without the CRDs there is no match for the kind. That is normal in a shoot that never had a GPU Operator.
		if err := s.list(ctx, kind); err != nil && !meta.IsNoMatchError(err) {
			return nil, err
		}
	}
	if installed {
		return sets.List(s.found), nil
	}

	namespace, err := s.get(ctx, namespaceKind, constants.OperatorNamespace)
	if err != nil {
		return nil, err
	}
	if s.isKept(namespace) {
		// The namespace is created first and the ClusterPolicy last. So the namespace alone is left over from an installation
		// that never finished.
		policy, err := s.get(ctx, clusterPolicyKind, clusterPolicyName)
		if err != nil && !meta.IsNoMatchError(err) {
			return nil, err
		}
		if s.isKept(policy) {
			return sets.List(s.found), nil
		}
	}

	for _, labels := range []client.MatchingLabels{
		{"app.kubernetes.io/component": "gpu-operator"},
		{"app.kubernetes.io/name": "node-feature-discovery"},
	} {
		if err := s.list(ctx, deploymentKind, labels); err != nil {
			return nil, err
		}
	}
	for _, name := range gpuoperator.CRDNames() {
		if _, err := s.get(ctx, crdKind, name); err != nil {
			return nil, err
		}
	}
	for _, name := range runtimeClassNames {
		if _, err := s.get(ctx, runtimeClassKind, name); err != nil {
			return nil, err
		}
	}
	return sets.List(s.found), nil
}

// search collects the names of foreign objects. It reads only metadata, so the client's scheme needn't know the kinds.
type search struct {
	shoot client.Client
	// owner is our ManagedResource.
	owner types.NamespacedName
	found sets.Set[string]
}

// list checks the objects of this kind in all namespaces.
func (s search) list(ctx context.Context, kind schema.GroupVersionKind, opts ...client.ListOption) error {
	objects := &metav1.PartialObjectMetadataList{}
	objects.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
	if err := s.shoot.List(ctx, objects, append(opts, client.Limit(listLimit))...); err != nil {
		return fmt.Errorf("can't list objects of kind %s in the shoot: %w", kind.Kind, err)
	}
	for _, object := range objects.Items {
		s.check(kind, object)
	}
	return nil
}

// get checks the cluster-scoped object with this name and returns its metadata, or nil if it doesn't exist.
func (s search) get(ctx context.Context, kind schema.GroupVersionKind, name string) (*metav1.PartialObjectMetadata, error) {
	object := &metav1.PartialObjectMetadata{}
	object.SetGroupVersionKind(kind)
	if err := s.shoot.Get(ctx, client.ObjectKey{Name: name}, object); apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("can't get the %s %s in the shoot: %w", kind.Kind, name, err)
	}
	s.check(kind, *object)
	return object, nil
}

// check remembers the object if it isn't ours. The kind is a parameter because the items of a list don't have it.
func (s search) check(kind schema.GroupVersionKind, object metav1.PartialObjectMetadata) {
	if s.isOurs(object) {
		return
	}
	name := object.Name
	if object.Namespace != "" {
		name = object.Namespace + "/" + object.Name
	}
	s.found.Insert(kind.Kind + " " + name)
}

// isKept tells whether the object exists, is ours, and stays.
func (s search) isKept(object *metav1.PartialObjectMetadata) bool {
	return object != nil && s.isOurs(*object) && object.DeletionTimestamp == nil
}

// isOurs tells whether our ManagedResource created the object, or the operator for our ClusterPolicy.
//
// gardener-resource-manager leaves the annotation on objects that it keeps after an uninstall. The cluster ID in it
// doesn't count, because a control plane migration changes it. The operator's own objects don't have the annotation, and
// they stay for a moment after their ClusterPolicy is gone. If the ClusterPolicy is somebody else's, that one is found.
func (s search) isOurs(object metav1.PartialObjectMetadata) bool {
	if controller := metav1.GetControllerOf(&object); controller != nil &&
		schema.FromAPIVersionAndKind(controller.APIVersion, controller.Kind).GroupKind() == clusterPolicyKind.GroupKind() &&
		controller.Name == clusterPolicyName {
		return true
	}
	_, owner, err := resourcesv1alpha1helper.SplitOrigin(object.Annotations[resourcesv1alpha1.OriginAnnotation])
	return err == nil && owner == s.owner
}
