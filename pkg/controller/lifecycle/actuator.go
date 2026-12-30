// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package lifecycle installs the GPU Operator in shoots with GPU worker pools and removes it again.
package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	"github.com/gardener/gardener/extensions/pkg/controller/extension"
	v1beta1helper "github.com/gardener/gardener/pkg/api/core/v1beta1/helper"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	gardenerutils "github.com/gardener/gardener/pkg/utils/gardener"
	"github.com/gardener/gardener/pkg/utils/managedresources"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/foreign"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpuoperator"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/gpupool"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/webhook"
)

const (
	// deletionTimeout is how long Delete and Migrate wait for the ManagedResource to go. gardenlet waits 3 minutes for them.
	deletionTimeout = 2 * time.Minute
	// shootTimeout is how long the shoot may take to answer. Otherwise, a few shoots that don't answer could occupy all
	// workers of the controller for minutes.
	shootTimeout = 30 * time.Second
)

// ShootClientFunc returns a new client for the shoot whose control plane is in this namespace of the seed.
type ShootClientFunc func(ctx context.Context, seed client.Client, namespace string) (client.Client, error)

type actuator struct {
	seed        client.Client
	shootClient ShootClientFunc
}

// NewActuator returns an actuator that manages the GPU Operator through a ManagedResource in the seed. It asks for a
// new shoot client whenever it needs one.
func NewActuator(seed client.Client, shootClient ShootClientFunc) extension.Actuator {
	return &actuator{seed: seed, shootClient: shootClient}
}

// Reconcile installs, updates or removes the GPU Operator, depending on the worker pools. It doesn't wait for the
// result: a new shoot has no nodes yet, and gardenlet replaces broken nodes only after this has succeeded.
func (a *actuator) Reconcile(ctx context.Context, log logr.Logger, ex *extensionsv1alpha1.Extension) error {
	cluster, err := extensionscontroller.GetCluster(ctx, a.seed, ex.Namespace)
	if err != nil {
		return fmt.Errorf("can't read the Cluster %s: %w", ex.Namespace, err)
	}
	if cluster.Shoot == nil {
		return fmt.Errorf("the Cluster %s has no Shoot", ex.Namespace)
	}

	// Waking up triggers another reconcile before the nodes come back.
	if extensionscontroller.IsHibernationEnabled(cluster) {
		return nil
	}

	if isSet(ex.Spec.ProviderConfig) {
		return v1beta1helper.NewErrorWithCodes(
			fmt.Errorf("the extension %s has no settings, remove its providerConfig from the Shoot", constants.ExtensionType),
			gardencorev1beta1.ErrorConfigurationProblem,
		)
	}

	pools, err := gpupool.Detect(cluster)
	if err != nil {
		return fmt.Errorf("can't look for GPU pools: %w", err)
	}
	if len(pools.Unknown) > 0 {
		log.Info("The CloudProfile doesn't have the machine types of some worker pools, so they are ignored", "pools", pools.Unknown)
	}
	ours, err := a.managedResource(ctx, ex.Namespace)
	if err != nil {
		return err
	}

	if len(pools.Supported) == 0 {
		// A pool with an unknown machine type may have GPUs that are in use.
		if ours == nil || len(pools.Unknown) > 0 {
			return nil
		}
		log.Info("Removing the GPU Operator, because no worker pool needs it")
		return managedresources.DeleteForShoot(ctx, a.seed, ex.Namespace, constants.ManagedResourceName)
	}

	if ours != nil && ours.DeletionTimestamp != nil {
		return fmt.Errorf("the previous GPU Operator is still being deleted; if this persists, check the conditions of the namespace %s in the shoot", constants.OperatorNamespace)
	}
	if err := a.checkResourceManager(ctx, ex.Namespace); err != nil {
		return err
	}
	if ours == nil {
		found, err := a.findForeign(ctx, ex.Namespace)
		if err != nil {
			return err
		}
		if len(found) > 0 {
			// The health check reports this in the Shoot's status.
			log.Info("Not installing the GPU Operator, because the shoot has objects of another installation", "objects", found)
			return nil
		}
	}

	data, err := gpuoperator.SecretData(gpuoperator.Config{
		KubernetesVersion: cluster.Shoot.Spec.Kubernetes.Version,
		SystemTolerations: gardenerutils.ExtractSystemComponentsTolerations(cluster.Shoot.Spec.Provider.Workers),
	})
	if err != nil {
		return err
	}
	return managedresources.CreateForShoot(ctx, a.seed, ex.Namespace, constants.ManagedResourceName, constants.ExtensionName, false, data)
}

// Delete removes the GPU Operator and waits until it is gone.
//
// It must not change the ManagedResource first. If the extension was removed from the Shoot, the resource manager no
// longer manages the operator's namespace. It can then still delete the objects, but not apply them.
func (a *actuator) Delete(ctx context.Context, _ logr.Logger, ex *extensionsv1alpha1.Extension) error {
	if err := managedresources.DeleteForShoot(ctx, a.seed, ex.Namespace, constants.ManagedResourceName); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, deletionTimeout)
	defer cancel()
	return managedresources.WaitUntilDeleted(ctx, a.seed, ex.Namespace, constants.ManagedResourceName)
}

// ForceDelete removes the GPU Operator and doesn't wait.
func (a *actuator) ForceDelete(ctx context.Context, _ logr.Logger, ex *extensionsv1alpha1.Extension) error {
	return managedresources.DeleteForShoot(ctx, a.seed, ex.Namespace, constants.ManagedResourceName)
}

// Migrate deletes the ManagedResource in this seed, but keeps the GPU Operator in the shoot.
func (a *actuator) Migrate(ctx context.Context, log logr.Logger, ex *extensionsv1alpha1.Extension) error {
	if err := managedresources.SetKeepObjects(ctx, a.seed, ex.Namespace, constants.ManagedResourceName, true); err != nil {
		return err
	}
	return a.Delete(ctx, log, ex)
}

// Restore creates the ManagedResource in the new seed. The objects that Migrate kept don't count as foreign.
func (a *actuator) Restore(ctx context.Context, log logr.Logger, ex *extensionsv1alpha1.Extension) error {
	return a.Reconcile(ctx, log, ex)
}

// managedResource returns our ManagedResource, or nil if it doesn't exist.
func (a *actuator) managedResource(ctx context.Context, namespace string) (*resourcesv1alpha1.ManagedResource, error) {
	managedResource := &resourcesv1alpha1.ManagedResource{}
	err := a.seed.Get(ctx, client.ObjectKey{Namespace: namespace, Name: constants.ManagedResourceName}, managedResource)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("can't read the ManagedResource %s: %w", constants.ManagedResourceName, err)
	}
	return managedResource, nil
}

// checkResourceManager fails if the shoot's gardener-resource-manager can't manage the namespace of the GPU Operator.
// That happens right after this extension was installed on the seed. gardenlet deploys the resource manager again when
// it retries, and then our webhook adds the argument.
func (a *actuator) checkResourceManager(ctx context.Context, namespace string) error {
	name := v1beta1constants.DeploymentNameGardenerResourceManager
	deployment := &appsv1.Deployment{}
	if err := a.seed.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, deployment); err != nil {
		return fmt.Errorf("can't read the Deployment %s: %w", name, err)
	}
	if !webhook.HasArgument(deployment) {
		return fmt.Errorf("the %s doesn't have the argument %s yet", name, constants.TargetNamespaceArgument)
	}
	return nil
}

// findForeign returns the names of objects in the shoot that belong to another installation.
func (a *actuator) findForeign(ctx context.Context, namespace string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, shootTimeout)
	defer cancel()

	shoot, err := a.shootClient(ctx, a.seed, namespace)
	if err != nil {
		return nil, fmt.Errorf("can't create a client for the shoot: %w", err)
	}
	found, err := foreign.Find(ctx, shoot, namespace, false)
	if err != nil {
		return nil, fmt.Errorf("can't look for another GPU Operator: %w", err)
	}
	return found, nil
}

// isSet tells whether the providerConfig has any content. Some tools write {} or null by default.
func isSet(providerConfig *runtime.RawExtension) bool {
	if providerConfig == nil || len(bytes.TrimSpace(providerConfig.Raw)) == 0 {
		return false
	}
	var settings map[string]any
	return json.Unmarshal(providerConfig.Raw, &settings) != nil || len(settings) > 0
}
