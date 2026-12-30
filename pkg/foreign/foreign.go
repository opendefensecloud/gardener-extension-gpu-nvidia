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
)

// Find returns readable names of objects that belong to another installation, sorted.
// controlPlaneNamespace identifies our ManagedResource. With installed=true, only a
// ClusterPolicy or GPUCluster that isn't ours counts.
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

	for _, labels := range []client.MatchingLabels{
		{"app.kubernetes.io/component": "gpu-operator"},
		{"app.kubernetes.io/name": "node-feature-discovery"},
	} {
		if err := s.list(ctx, deploymentKind, labels); err != nil {
			return nil, err
		}
	}
	for _, name := range gpuoperator.CRDNames() {
		if err := s.get(ctx, crdKind, name); err != nil {
			return nil, err
		}
	}
	if err := s.get(ctx, namespaceKind, constants.OperatorNamespace); err != nil {
		return nil, err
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

// list checks all objects of this kind in all namespaces.
func (s search) list(ctx context.Context, kind schema.GroupVersionKind, opts ...client.ListOption) error {
	objects := &metav1.PartialObjectMetadataList{}
	objects.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
	if err := s.shoot.List(ctx, objects, opts...); err != nil {
		return fmt.Errorf("can't list objects of kind %s in the shoot: %w", kind.Kind, err)
	}
	for _, object := range objects.Items {
		s.check(kind, object)
	}
	return nil
}

// get checks the cluster-scoped object with this name, if it exists.
func (s search) get(ctx context.Context, kind schema.GroupVersionKind, name string) error {
	object := &metav1.PartialObjectMetadata{}
	object.SetGroupVersionKind(kind)
	if err := s.shoot.Get(ctx, client.ObjectKey{Name: name}, object); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("can't get the %s %s in the shoot: %w", kind.Kind, name, err)
	}
	s.check(kind, *object)
	return nil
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

// isOurs tells whether our ManagedResource created the object. gardener-resource-manager leaves the annotation on
// objects that it keeps after an uninstall. The cluster ID in it doesn't count, because a control plane migration
// changes it.
func (s search) isOurs(object metav1.PartialObjectMetadata) bool {
	_, owner, err := resourcesv1alpha1helper.SplitOrigin(object.Annotations[resourcesv1alpha1.OriginAnnotation])
	return err == nil && owner == s.owner
}
