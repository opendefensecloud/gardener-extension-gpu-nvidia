// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package gpupool finds the worker pools of a shoot that have GPUs.
package gpupool

import (
	"errors"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	v1beta1constants "github.com/gardener/gardener/pkg/apis/core/v1beta1/constants"
	"k8s.io/utils/ptr"
)

// The only OS and architecture that have driver images.
const (
	supportedImage        = "gardenlinux"
	supportedArchitecture = v1beta1constants.ArchitectureAMD64
)

// Pool is a worker pool whose machine type has GPUs.
type Pool struct {
	Name, MachineType, Image, ImageVersion, Architecture string
	// GPUs is the number of GPUs per node.
	GPUs int64
}

// Result lists the worker pools that matter for GPUs, in the order of the Shoot. Pools without GPUs aren't in it.
type Result struct {
	// Supported are the GPU pools that can get a driver, judged by OS name and architecture only. The driver image for
	// their OS version may still be missing, see package osversions.
	Supported []Pool
	// Unsupported are all other GPU pools.
	Unsupported []Pool
	// Unknown are the names of the pools whose machine type isn't in the CloudProfile, so they may have GPUs or not.
	Unknown []string
}

// Detect sorts the worker pools of the shoot. It fails if the Cluster has no Shoot or no CloudProfile.
func Detect(cluster *extensionscontroller.Cluster) (Result, error) {
	if cluster == nil || cluster.Shoot == nil {
		return Result{}, errors.New("the Cluster has no Shoot")
	}
	if cluster.CloudProfile == nil {
		return Result{}, errors.New("the Cluster has no CloudProfile")
	}

	var result Result
	for _, worker := range cluster.Shoot.Spec.Provider.Workers {
		gpus, known := MachineTypeGPUs(cluster, worker.Machine.Type)
		if !known {
			result.Unknown = append(result.Unknown, worker.Name)
			continue
		}
		if gpus <= 0 {
			continue
		}

		pool := Pool{
			Name:         worker.Name,
			MachineType:  worker.Machine.Type,
			Architecture: ptr.Deref(worker.Machine.Architecture, v1beta1constants.ArchitectureAMD64),
			GPUs:         gpus,
		}
		if image := worker.Machine.Image; image != nil {
			pool.Image = image.Name
			pool.ImageVersion = ptr.Deref(image.Version, "")
		}

		if pool.Image == supportedImage && pool.Architecture == supportedArchitecture {
			result.Supported = append(result.Supported, pool)
		} else {
			result.Unsupported = append(result.Unsupported, pool)
		}
	}
	return result, nil
}

// MachineTypeGPUs returns how many GPUs a machine type has. known is false if the CloudProfile doesn't have the type.
func MachineTypeGPUs(cluster *extensionscontroller.Cluster, machineType string) (count int64, known bool) {
	if cluster == nil || cluster.CloudProfile == nil {
		return 0, false
	}
	for _, candidate := range cluster.CloudProfile.Spec.MachineTypes {
		if candidate.Name == machineType {
			return candidate.GPU.Value(), true
		}
	}
	return 0, false
}
