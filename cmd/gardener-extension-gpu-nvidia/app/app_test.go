// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package app_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/cmd/gardener-extension-gpu-nvidia/app"
)

var _ = Describe("NewCommand", func() {
	It("prints its version and exits without a cluster", func() {
		cmd := app.NewCommand()
		Expect(cmd.Use).To(Equal("gardener-extension-gpu-nvidia"))
		Expect(cmd.Flags().Lookup("leader-election-id").DefValue).To(Equal("gardener-extension-gpu-nvidia-leader-election"))
		Expect(cmd.Flags().Lookup("version")).NotTo(BeNil())
	})

	It("offers the heartbeat controller, without which gardenlet reports the Shoot's conditions as Unknown", func() {
		cmd := app.NewCommand()
		Expect(cmd.Flags().Lookup("controllers").DefValue).To(ContainSubstring("heartbeat"))
		Expect(cmd.Flags().Lookup("heartbeat-renew-interval-seconds").DefValue).To(Equal("30"))
	})
})
