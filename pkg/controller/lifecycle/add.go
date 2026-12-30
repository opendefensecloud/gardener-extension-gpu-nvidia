// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package lifecycle

import (
	"context"

	extensionsconfigv1alpha1 "github.com/gardener/gardener/extensions/pkg/apis/config/v1alpha1"
	"github.com/gardener/gardener/extensions/pkg/controller/extension"
	"github.com/gardener/gardener/extensions/pkg/util"
	extensionsv1alpha1 "github.com/gardener/gardener/pkg/apis/extensions/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

// ControllerName is the name of the controller.
const ControllerName = "gpu-nvidia-lifecycle"

// DefaultAddOptions are the options that AddToManager uses.
var DefaultAddOptions AddOptions

// AddOptions are the options of the controller.
type AddOptions struct {
	// ControllerOptions are the general options of a controller.
	ControllerOptions controller.Options
	// IgnoreOperationAnnotation makes the controller react to changes of the Extension's spec, and no longer to
	// gardenlet's requests. It then doesn't notice changes of the worker pools.
	IgnoreOperationAnnotation bool
}

// AddToManager adds a controller for the Extension resources of our type to the manager.
func AddToManager(ctx context.Context, mgr manager.Manager) error {
	return extension.Add(mgr, extension.AddArgs{
		Actuator:          NewActuator(mgr.GetClient(), newShootClient),
		Name:              ControllerName,
		FinalizerSuffix:   constants.ExtensionType,
		ControllerOptions: DefaultAddOptions.ControllerOptions,
		Predicates:        extension.DefaultPredicates(ctx, mgr, DefaultAddOptions.IgnoreOperationAnnotation),
		Type:              constants.ExtensionType,
		ExtensionClasses:  []extensionsv1alpha1.ExtensionClass{extensionsv1alpha1.ExtensionClassShoot},
	})
}

// newShootClient returns a client that reads from the shoot's API server without a cache. Don't keep it: it remembers
// which kinds the shoot has.
func newShootClient(ctx context.Context, seed client.Client, namespace string) (client.Client, error) {
	_, shoot, err := util.NewClientForShoot(ctx, seed, namespace, client.Options{}, extensionsconfigv1alpha1.RESTOptions{})
	return shoot, err
}
