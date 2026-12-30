// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package webhook lets the shoot's gardener-resource-manager manage the namespace of the GPU Operator.
//
// By default, it only manages a few fixed namespaces in a shoot. Gardener may get a setting for this, which would
// replace this package: https://github.com/gardener/gardener/issues/14427
package webhook

import (
	extensionswebhook "github.com/gardener/gardener/extensions/pkg/webhook"
	"github.com/gardener/gardener/extensions/pkg/webhook/controlplane/genericmutator"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

// Name is the name of the webhook.
const Name = "resource-manager"

// New returns the webhook for the Deployment of the gardener-resource-manager in the control planes of shoots that
// have this extension.
func New(mgr manager.Manager) (*extensionswebhook.Webhook, error) {
	// The serializers are only used for OperatingSystemConfigs, which this webhook doesn't get.
	mutator := genericmutator.NewMutator(mgr, NewEnsurer(), nil, nil, nil, log.Log.WithName(Name))

	return extensionswebhook.New(mgr, extensionswebhook.Args{
		Name:   Name,
		Path:   "/webhooks/" + Name,
		Target: extensionswebhook.TargetSeed,
		NamespaceSelector: extensionswebhook.BuildExtensionTypeNamespaceSelector(constants.ExtensionType, []extensionsv1alpha1.ExtensionClass{
			extensionsv1alpha1.ExtensionClassShoot,
		}),
		ObjectSelector: &metav1.LabelSelector{
			MatchLabels: map[string]string{v1beta1constants.LabelApp: v1beta1constants.DeploymentNameGardenerResourceManager},
		},
		Mutators: map[extensionswebhook.Mutator][]extensionswebhook.Type{
			mutator: {{Obj: &appsv1.Deployment{}}},
		},
	})
}
