// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/cmd/gardener-extension-gpu-nvidia/app"
)

var _ = Describe("NewCommand", func() {
	It("has the name of the extension, its own leader election ID and a flag for the version", func() {
		cmd := app.NewCommand()
		Expect(cmd.Use).To(Equal("gardener-extension-gpu-nvidia"))
		Expect(cmd.Flags().Lookup("leader-election-id").DefValue).To(Equal("gardener-extension-gpu-nvidia-leader-election"))
		Expect(cmd.Flags().Lookup("version")).NotTo(BeNil())
	})

	It("runs all controllers by default", func() {
		controllers, err := app.NewCommand().Flags().GetStringSlice("controllers")
		Expect(err).NotTo(HaveOccurred())
		// Without the heartbeat, gardenlet reports the Shoot's conditions as Unknown.
		Expect(controllers).To(ConsistOf("heartbeat", "gpu-nvidia-lifecycle", "gpu-nvidia-healthcheck"))
	})

	It("can't be told to ignore gardenlet's requests, because it would then miss changes of the worker pools", func() {
		Expect(app.NewCommand().Flags().Lookup("ignore-operation-annotation")).To(BeNil())
	})

	It("renews the heartbeat well within the 5 minutes that gardenlet waits for it", func() {
		Expect(app.NewCommand().Flags().Lookup("heartbeat-renew-interval-seconds").DefValue).To(Equal("30"))
	})

	It("gives GPU nodes 15 minutes by default", func() {
		deadline, err := app.NewCommand().Flags().GetDuration("gpu-node-deadline")
		Expect(err).NotTo(HaveOccurred())
		Expect(deadline).To(Equal(15 * time.Minute))
	})
})
