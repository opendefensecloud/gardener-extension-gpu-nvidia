// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package webhook

import (
	"context"
	"fmt"
	"slices"

	extensionswebhook "github.com/gardener/gardener/extensions/pkg/webhook"
	extensionscontextwebhook "github.com/gardener/gardener/extensions/pkg/webhook/context"
	"github.com/gardener/gardener/extensions/pkg/webhook/controlplane/genericmutator"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

type ensurer struct {
	genericmutator.NoopEnsurer
}

// NewEnsurer returns an ensurer that only changes the Deployment of the shoot's gardener-resource-manager.
func NewEnsurer() genericmutator.Ensurer {
	return &ensurer{}
}

// EnsureGardenerResourceManagerDeployment adds constants.TargetNamespaceArgument if it is missing.
//
// Other extensions add the same flag with their own namespace. The library's EnsureStringWithPrefix and
// EnsureStringWithPrefixContains would change their arguments, so they can't be used here.
func (e *ensurer) EnsureGardenerResourceManagerDeployment(_ context.Context, _ extensionscontextwebhook.GardenContext, deployment, _ *appsv1.Deployment) error {
	container := resourceManagerContainer(deployment)
	if container == nil {
		return fmt.Errorf("the Deployment %s/%s has no container %q",
			deployment.Namespace, deployment.Name, v1beta1constants.DeploymentNameGardenerResourceManager)
	}
	if !slices.Contains(container.Args, constants.TargetNamespaceArgument) {
		container.Args = append(container.Args, constants.TargetNamespaceArgument)
	}
	return nil
}

// HasArgument tells whether the gardener-resource-manager in the Deployment manages the namespace of the GPU Operator.
func HasArgument(deployment *appsv1.Deployment) bool {
	if deployment == nil {
		return false
	}
	container := resourceManagerContainer(deployment)
	return container != nil && slices.Contains(container.Args, constants.TargetNamespaceArgument)
}

// resourceManagerContainer returns nil if there is no such container. It has the same name as the Deployment.
func resourceManagerContainer(deployment *appsv1.Deployment) *corev1.Container {
	return extensionswebhook.ContainerWithName(deployment.Spec.Template.Spec.Containers, v1beta1constants.DeploymentNameGardenerResourceManager)
}
