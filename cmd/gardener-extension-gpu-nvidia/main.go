// SPDX-FileCopyrightText: Contributors to the Gardener project
// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0
//
// Copied from github.com/gardener/gardener-extension-registry-cache. Changed: names.

// The gardener-extension-gpu-nvidia binary runs the extension on a seed.
package main

import (
	"os"

	"github.com/gardener/gardener/pkg/logger"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/cmd/gardener-extension-gpu-nvidia/app"
)

func main() {
	logf.SetLogger(logger.MustNewZapLogger(logger.InfoLevel, logger.FormatJSON))

	if err := app.NewCommand().ExecuteContext(signals.SetupSignalHandler()); err != nil {
		logf.Log.Error(err, "Error executing the main controller command")
		os.Exit(1)
	}
}
