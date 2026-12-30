// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"context"
	"time"

	extensionsconfigv1alpha1 "github.com/gardener/gardener/extensions/pkg/apis/config/v1alpha1"
	"github.com/gardener/gardener/extensions/pkg/controller/healthcheck"
	gardencorev1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/clock"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

const (
	// ControllerName is the name that switches the controller on or off. The library gives the controller another name.
	ControllerName = "gpu-nvidia-healthcheck"

	// syncPeriod is the time between two checks of the same shoot.
	syncPeriod = 30 * time.Second
	// installationDeadline is the time that the GPU Operator has to start working.
	installationDeadline = 15 * time.Minute
)

// DefaultAddOptions are the options that AddToManager uses.
var DefaultAddOptions = AddOptions{NodeDeadline: 15 * time.Minute}

// AddOptions are the options of the controller.
type AddOptions struct {
	// ControllerOptions are the general options of a controller.
	ControllerOptions controller.Options
	// NodeDeadline is the time that a ready node has to offer all its GPUs.
	NodeDeadline time.Duration
}

// AddToManager adds a controller that writes the results of our checks into the Extension resources of our type.
func AddToManager(_ context.Context, mgr manager.Manager) error {
	args, checks := registration(DefaultAddOptions)
	return healthcheck.DefaultRegistration(
		constants.ExtensionType,
		extensionsv1alpha1.SchemeGroupVersion.WithKind(extensionsv1alpha1.ExtensionResource),
		func() client.ObjectList { return &extensionsv1alpha1.ExtensionList{} },
		func() extensionsv1alpha1.Object { return &extensionsv1alpha1.Extension{} },
		mgr,
		args,
		nil,
		checks,
		nil,
	)
}

// registration returns the arguments for the library, and our checks with the conditions of the Shoot that they belong
// to.
//
// The library's CheckManagedResource isn't among them, because gardenlet already checks every ManagedResource of a shoot
// for SystemComponentsHealthy. But it only does so if no extension reports a problem there. So whenever the installation
// check reports one, it adds the error of the resource manager to its message.
func registration(options AddOptions) (healthcheck.DefaultAddArgs, []healthcheck.ConditionTypeToHealthCheck) {
	args := healthcheck.DefaultAddArgs{
		Controller:        options.ControllerOptions,
		HealthCheckConfig: extensionsconfigv1alpha1.HealthCheckConfig{SyncPeriod: metav1.Duration{Duration: syncPeriod}},
		ExtensionClasses:  []extensionsv1alpha1.ExtensionClass{extensionsv1alpha1.ExtensionClassShoot},
	}
	return args, []healthcheck.ConditionTypeToHealthCheck{
		{
			ConditionType: string(gardencorev1beta1.ShootEveryNodeReady),
			HealthCheck:   NewNodeCheck(options.NodeDeadline, clock.RealClock{}),
		},
		{
			ConditionType: string(gardencorev1beta1.ShootSystemComponentsHealthy),
			HealthCheck:   NewInstallationCheck(installationDeadline, clock.RealClock{}),
		},
	}
}
