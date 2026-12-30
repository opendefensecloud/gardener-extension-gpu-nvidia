// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package constants holds the names that several packages share.
package constants

import corev1 "k8s.io/api/core/v1"

const (
	// ExtensionType is the type that a Shoot names in spec.extensions.
	ExtensionType = "gpu-nvidia"
	// ExtensionName is the name of the extension on the seed.
	ExtensionName = "gardener-extension-gpu-nvidia"
	// ManagedResourceName is the name of the ManagedResource that holds the GPU Operator.
	ManagedResourceName = "extension-gpu-nvidia"
	// OperatorNamespace is the namespace of the GPU Operator in the shoot.
	OperatorNamespace = "gpu-operator"
	// TargetNamespaceArgument lets the shoot's gardener-resource-manager manage OperatorNamespace.
	TargetNamespaceArgument = "--extra-target-namespace=gpu-operator"
	// GPUResource is the resource that a node with working NVIDIA GPUs offers.
	GPUResource = corev1.ResourceName("nvidia.com/gpu")
)
