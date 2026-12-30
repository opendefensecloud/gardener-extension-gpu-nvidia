// SPDX-FileCopyrightText: Contributors to the Gardener project
// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0
//
// Copied from github.com/gardener/gardener-extension-registry-cache. Changed: names, no configuration file, no
// webhooks, and only the heartbeat controller.

package app

import (
	"os"

	extensionscmdcontroller "github.com/gardener/gardener/extensions/pkg/controller/cmd"
	extensionsheartbeatcontroller "github.com/gardener/gardener/extensions/pkg/controller/heartbeat"
	extensionsheartbeatcmd "github.com/gardener/gardener/extensions/pkg/controller/heartbeat/cmd"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
)

type options struct {
	generalOptions     *extensionscmdcontroller.GeneralOptions
	restOptions        *extensionscmdcontroller.RESTOptions
	managerOptions     *extensionscmdcontroller.ManagerOptions
	controllerOptions  *extensionscmdcontroller.ControllerOptions
	heartbeatOptions   *extensionsheartbeatcmd.Options
	controllerSwitches *extensionscmdcontroller.SwitchOptions
	reconcileOptions   *extensionscmdcontroller.ReconcilerOptions
	optionAggregator   extensionscmdcontroller.OptionAggregator
}

func newOptions() *options {
	o := &options{
		generalOptions: &extensionscmdcontroller.GeneralOptions{},
		restOptions:    &extensionscmdcontroller.RESTOptions{},
		managerOptions: &extensionscmdcontroller.ManagerOptions{
			LeaderElection:          true,
			LeaderElectionID:        extensionscmdcontroller.LeaderElectionNameID(constants.ExtensionName),
			LeaderElectionNamespace: os.Getenv("LEADER_ELECTION_NAMESPACE"),
		},
		controllerOptions: &extensionscmdcontroller.ControllerOptions{
			MaxConcurrentReconciles: 5,
		},
		heartbeatOptions: &extensionsheartbeatcmd.Options{
			ExtensionName: constants.ExtensionName,
			Namespace:     os.Getenv("LEADER_ELECTION_NAMESPACE"),
		},
		controllerSwitches: extensionscmdcontroller.NewSwitchOptions(
			extensionscmdcontroller.Switch(extensionsheartbeatcontroller.ControllerName, extensionsheartbeatcontroller.AddToManager),
		),
		reconcileOptions: &extensionscmdcontroller.ReconcilerOptions{},
	}

	o.optionAggregator = extensionscmdcontroller.NewOptionAggregator(
		o.generalOptions,
		o.restOptions,
		o.managerOptions,
		o.controllerOptions,
		extensionscmdcontroller.PrefixOption("heartbeat-", o.heartbeatOptions),
		o.controllerSwitches,
		o.reconcileOptions,
	)

	return o
}
