// SPDX-FileCopyrightText: Contributors to the Gardener project
// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0
//
// Copied from github.com/gardener/gardener-extension-registry-cache. Changed: names, the types without a client
// cache, the scheme is set before the manager is created, no configuration file, and our own controllers and webhook.

// Package app contains the command that runs the extension.
package app

import (
	"context"
	"fmt"

	extensionscontroller "github.com/gardener/gardener/extensions/pkg/controller"
	extensionsheartbeatcontroller "github.com/gardener/gardener/extensions/pkg/controller/heartbeat"
	"github.com/gardener/gardener/extensions/pkg/util"
	resourcesv1alpha1 "github.com/gardener/gardener/pkg/apis/resources/v1alpha1"
	gardenerhealthz "github.com/gardener/gardener/pkg/healthz"
	"github.com/spf13/cobra"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	componentbaseconfigv1alpha1 "k8s.io/component-base/config/v1alpha1"
	"k8s.io/component-base/version"
	"k8s.io/component-base/version/verflag"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/constants"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/healthcheck"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/controller/lifecycle"
)

var log = logf.Log.WithName(constants.ExtensionName)

// NewCommand creates the command that runs the extension.
func NewCommand() *cobra.Command {
	opts := newOptions()

	cmd := &cobra.Command{
		Use:           constants.ExtensionName,
		Short:         "Installs the NVIDIA GPU Operator in shoots with GPU worker pools and reports its health.",
		SilenceErrors: true,

		RunE: func(cmd *cobra.Command, _ []string) error {
			verflag.PrintAndExitIfRequested()

			log.Info("Starting "+constants.ExtensionName, "version", version.Get())

			if err := opts.optionAggregator.Complete(); err != nil {
				return fmt.Errorf("error completing options: %w", err)
			}

			if err := opts.heartbeatOptions.Validate(); err != nil {
				return err
			}
			cmd.SilenceUsage = true
			return opts.run(cmd.Context())
		},
	}

	verflag.AddFlags(cmd.Flags())
	opts.optionAggregator.AddFlags(cmd.Flags())

	return cmd
}

func (o *options) run(ctx context.Context) error {
	restConfig := o.restOptions.Completed().Config
	util.ApplyClientConnectionConfigurationToRESTConfig(&componentbaseconfigv1alpha1.ClientConnectionConfiguration{
		QPS:   100.0,
		Burst: 130,
	}, restConfig)

	mgr, err := manager.New(restConfig, o.completedManagerOptions())
	if err != nil {
		return fmt.Errorf("could not instantiate controller-manager: %w", err)
	}

	if err := o.addToManager(ctx, mgr); err != nil {
		return err
	}

	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("error running manager: %w", err)
	}

	return nil
}

func (o *options) completedManagerOptions() manager.Options {
	opts := o.managerOptions.Completed().Options()
	// The manager's client looks up the kinds below as soon as it is created. Adding them to the scheme later is too late.
	opts.Scheme = extensionscontroller.ExtensionsScheme
	// Read these live. A cache would hold all of them in the seed, and would need the right to list and watch them. It
	// could also miss a ManagedResource that we just created, and then Delete would leave the GPU Operator behind.
	opts.Client = client.Options{
		Cache: &client.CacheOptions{
			DisableFor: []client.Object{
				&corev1.Secret{},
				&appsv1.Deployment{},
				&resourcesv1alpha1.ManagedResource{},
				&coordinationv1.Lease{},
				&admissionregistrationv1.MutatingWebhookConfiguration{},
			},
		},
	}
	return opts
}

// addToManager adds everything that runs in the manager.
func (o *options) addToManager(ctx context.Context, mgr manager.Manager) error {
	controllerConfig := o.controllerOptions.Completed()
	controllerConfig.Apply(&lifecycle.DefaultAddOptions.ControllerOptions)
	controllerConfig.Apply(&healthcheck.DefaultAddOptions.ControllerOptions)
	o.reconcileOptions.Completed().Apply(&lifecycle.DefaultAddOptions.IgnoreOperationAnnotation)
	healthcheck.DefaultAddOptions.NodeDeadline = o.gpuNodeOptions.deadline
	o.heartbeatOptions.Completed().Apply(&extensionsheartbeatcontroller.DefaultAddOptions)

	if err := o.controllerSwitches.Completed().AddToManager(ctx, mgr); err != nil {
		return fmt.Errorf("could not add controllers to manager: %w", err)
	}

	if _, err := o.webhookOptions.Completed().AddToManager(ctx, mgr, nil); err != nil {
		return fmt.Errorf("could not add the webhook to manager: %w", err)
	}

	if err := mgr.AddReadyzCheck("informer-sync", gardenerhealthz.NewCacheSyncHealthz(mgr.GetCache())); err != nil {
		return fmt.Errorf("could not add ready check for informers: %w", err)
	}

	if err := mgr.AddReadyzCheck("webhook-server", mgr.GetWebhookServer().StartedChecker()); err != nil {
		return fmt.Errorf("could not add ready check for the webhook server: %w", err)
	}

	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return fmt.Errorf("could not add health check to manager: %w", err)
	}

	return nil
}
