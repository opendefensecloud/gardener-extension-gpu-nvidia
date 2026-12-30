// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package osversions_test

import (
	_ "embed"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

//go:embed versions.yaml
var versionsYAML []byte

var _ = Describe("the embedded list", func() {
	It("pins the installer and the driver", func() {
		Expect(osversions.Installer()).To(Equal("1.31.0"))
		Expect(osversions.Driver()).To(Equal("580"))
	})

	It("knows which versions have a driver image", func() {
		Expect(osversions.Listed("2150.17.0")).To(BeTrue())
		Expect(osversions.Listed("2150.99.0")).To(BeFalse())
		Expect(osversions.Listed("")).To(BeFalse())
	})

	It("starts with the newest version", func() {
		Expect(osversions.Supported()[0]).To(Equal("2150.19.0"))
	})

	It("can't be changed through the result of Supported", func() {
		osversions.Supported()[0] = "changed"
		Expect(osversions.Supported()[0]).To(Equal("2150.19.0"))
	})

	It("has a kernel and a digest for every version", func() {
		list, err := osversions.Parse(versionsYAML)
		Expect(err).NotTo(HaveOccurred())
		Expect(list.Versions).NotTo(BeEmpty())
		for _, version := range list.Versions {
			Expect(version.Kernel).To(MatchRegexp(`^\d+\.\d+\.\d+$`), version.OS)
			Expect(version.Digest).To(MatchRegexp(`^sha256:[0-9a-f]{64}$`), version.OS)
		}
	})
})

var _ = Describe("Parse", func() {
	It("sorts by number, newest first", func() {
		list, err := osversions.Parse([]byte(`
installer: 1.31.0
driver: "580"
versions:
- os: 2150.9.0
- os: 2150.10.0
- os: 2150.0.0
`))
		Expect(err).NotTo(HaveOccurred())
		Expect(list).To(Equal(osversions.List{
			Installer: "1.31.0",
			Driver:    "580",
			Versions:  []osversions.Version{{OS: "2150.10.0"}, {OS: "2150.9.0"}, {OS: "2150.0.0"}},
		}))
	})

	It("names a version that isn't a number", func() {
		_, err := osversions.Parse([]byte("versions: [{os: 2150.1.0}, {os: latest}]"))
		Expect(err).To(MatchError(ContainSubstring("latest")))
	})

	It("rejects unknown keys", func() {
		_, err := osversions.Parse([]byte("instaler: 1.31.0"))
		Expect(err).To(MatchError(ContainSubstring("instaler")))
	})
})
