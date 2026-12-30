// SPDX-FileCopyrightText: Contributors to the Gardener project
// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0
//
// Copied from github.com/gardener/gardener-extension-registry-cache. Changed: names, no configuration file, our own
// controllers and webhook, and the option for GPU nodes.

package app

import (
	"errors"
	"os"
	"time"

	extensionscmdcontroller "github.com/gardener/gardener/extensions/pkg/controller/cmd"
	extensionsheartbeatcontroller "github.com/gardener/gardener/extensions/pkg/controller/heartbeat"
	extensionsheartbeatcmd "github.com/gardener/gardener/extensions/pkg/controller/heartbeat/cmd"
	extensionscmdwebhook "github.com/gardener/gardener/extensions/pkg/webhook/cmd"
	"github.com/spf13/pflag"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/healthcheck"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/webhook"
)

type options struct {
	generalOptions     *extensionscmdcontroller.GeneralOptions
	restOptions        *extensionscmdcontroller.RESTOptions
	managerOptions     *extensionscmdcontroller.ManagerOptions
	controllerOptions  *extensionscmdcontroller.ControllerOptions
	heartbeatOptions   *extensionsheartbeatcmd.Options
	controllerSwitches *extensionscmdcontroller.SwitchOptions
	reconcileOptions   *extensionscmdcontroller.ReconcilerOptions
	webhookOptions     *extensionscmdwebhook.AddToManagerOptions
	gpuNodeOptions     *gpuNodeOptions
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
			extensionscmdcontroller.Switch(lifecycle.ControllerName, lifecycle.AddToManager),
			extensionscmdcontroller.Switch(healthcheck.ControllerName, healthcheck.AddToManager),
		),
		reconcileOptions: &extensionscmdcontroller.ReconcilerOptions{},
		// Our webhook is for the seed, so the options for webhooks in shoots stay empty.
		webhookOptions: extensionscmdwebhook.NewAddToManagerOptions(
			constants.ExtensionType,
			"",
			nil,
			nil,
			&extensionscmdwebhook.ServerOptions{},
			extensionscmdwebhook.NewSwitchOptions(extensionscmdwebhook.Switch(webhook.Name, webhook.New)),
		),
		gpuNodeOptions: &gpuNodeOptions{deadline: healthcheck.DefaultAddOptions.NodeDeadline},
	}

	o.optionAggregator = extensionscmdcontroller.NewOptionAggregator(
		o.generalOptions,
		o.restOptions,
		o.managerOptions,
		o.controllerOptions,
		extensionscmdcontroller.PrefixOption("heartbeat-", o.heartbeatOptions),
		o.controllerSwitches,
		o.reconcileOptions,
		o.webhookOptions,
		o.gpuNodeOptions,
	)

	return o
}

// gpuNodeOptions are the options of the check that looks at GPU nodes.
type gpuNodeOptions struct {
	deadline time.Duration
}

// AddFlags implements Flagger.AddFlags.
func (o *gpuNodeOptions) AddFlags(fs *pflag.FlagSet) {
	fs.DurationVar(&o.deadline, "gpu-node-deadline", o.deadline, "How long a ready GPU node may take to offer all its GPUs before the shoot reports a problem.")
}

// Complete implements Completer.Complete.
func (o *gpuNodeOptions) Complete() error {
	if o.deadline <= 0 {
		return errors.New("--gpu-node-deadline must be greater than 0")
	}
	return nil
}
