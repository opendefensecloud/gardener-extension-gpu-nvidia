// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

// now is the time of all tests, shortly before the end of a day.
var now = time.Date(2027, time.January, 30, 23, 59, 0, 0, time.UTC)

const oneException = `
only-fixed: false
ignore:
- vulnerability: CVE-2027-0001
  package:
    name: example.com/module
  reason: "Expires 2027-01-31. The vulnerable function isn't linked into our binary."
`

// repo returns a directory with what the command reads from the repo.
func repo(grypeConfig string) string {
	dir := GinkgoT().TempDir()
	Expect(os.WriteFile(filepath.Join(dir, ".grype.yaml"), []byte(grypeConfig), 0o600)).To(Succeed())
	charts := filepath.Join(dir, "pkg", "gpuoperator")
	Expect(os.MkdirAll(charts, 0o700)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(charts, "gpu-operator-v1.2.3.tgz"), nil, 0o600)).To(Succeed())
	goMod := "require (\n\tgithub.com/gardener/gardener v1.200.3\n\tgithub.com/gardener/gardener/pkg/apis v1.200.4\n)\n"
	Expect(os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o600)).To(Succeed())
	return dir
}

// execute runs the command and returns what it prints.
func execute(dir string, args ...string) (string, error) {
	var out bytes.Buffer
	err := run(dir, args, now, &out)
	return out.String(), err
}

var _ = Describe("exceptions", func() {
	It("says that there are none", func() {
		for _, config := range []string{"", "ignore:\n", "ignore: []\n"} {
			Expect(execute(repo(config), "exceptions")).To(Equal("There are no exceptions.\n"))
		}
	})

	It("lists them with their reason", func() {
		config := oneException + `
- vulnerability: GHSA-aaaa-bbbb-cccc
  reason: |
    Expires 2028-02-29. Only affects
    Windows.
`
		Expect(execute(repo(config), "exceptions")).To(Equal(
			"- CVE-2027-0001 in example.com/module: Expires 2027-01-31. The vulnerable function isn't linked into our binary.\n" +
				"- GHSA-aaaa-bbbb-cccc: Expires 2028-02-29. Only affects Windows.\n"))
	})

	DescribeTable("rejects an entry", func(entry, message string) {
		out, err := execute(repo("ignore:\n"+entry), "exceptions")
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(out).To(BeEmpty())
	},
		Entry("without a reason", `- vulnerability: CVE-1`, `CVE-1: the reason has to start with "Expires YYYY-MM-DD." and then say why`),
		Entry("without a date", `- {vulnerability: CVE-1, reason: "Not linked."}`, "CVE-1: the reason has to start with"),
		Entry("with the date elsewhere", `- {vulnerability: CVE-1, reason: "Not linked. Expires 2027-12-31."}`, "CVE-1: the reason has to start with"),
		Entry("with only a date", `- {vulnerability: CVE-1, reason: "Expires 2027-12-31."}`, "CVE-1: the reason has to start with"),
		Entry("with another format of the date", `- {vulnerability: CVE-1, reason: "Expires 31.12.2027. Not linked."}`, "CVE-1: the reason has to start with"),
		Entry("with a date that doesn't exist", `- {vulnerability: CVE-1, reason: "Expires 2027-02-30. Not linked."}`, "CVE-1: 2027-02-30 isn't a date"),
		Entry("that expired long ago", `- {vulnerability: CVE-1, reason: "Expires 2026-12-31. Not linked."}`, "CVE-1: the exception expired on 2026-12-31"),
		Entry("that expires today", `- {vulnerability: CVE-1, reason: "Expires 2027-01-30. Not linked."}`, "CVE-1: the exception expired on 2027-01-30"),
		Entry("for all findings of a package", `- {package: {name: example.com/module}, reason: "Expires 2027-12-31. Not linked."}`, "entry 1 names no vulnerability"),
	)

	// A setting can hide findings without a reason, an expiry date and an entry in the release notes.
	DescribeTable("rejects a setting that nobody has checked", func(config, message string) {
		out, err := execute(repo(config), "exceptions")
		Expect(err).To(MatchError(And(ContainSubstring(".grype.yaml"), ContainSubstring(message))))
		Expect(out).To(BeEmpty())
	},
		Entry("that leaves out files", "ignore: []\nexclude: ['**']\n", `"exclude"`),
		Entry("that leaves out findings without a fix", "ignore: []\nonly-fixed: true\n", "only-fixed"),
		Entry("in an exception", oneException+"  fix-state: unknown\n", `"fix-state"`),
		Entry("in the package of an exception", "ignore:\n- {vulnerability: CVE-1, reason: 'Expires 2027-12-31. Not linked.', package: {type: deb}}\n", `"type"`),
	)

	It("names all entries that are wrong", func() {
		_, err := execute(repo("ignore:\n- vulnerability: CVE-1\n- reason: x\n- vulnerability: CVE-3\n"), "exceptions")
		Expect(err).To(MatchError(And(ContainSubstring("CVE-1: "), ContainSubstring("entry 2 "), ContainSubstring("CVE-3: "))))
	})

	It("fails if the file is missing or can't be read", func() {
		_, err := execute(GinkgoT().TempDir(), "exceptions")
		Expect(err).To(MatchError(os.ErrNotExist))
		_, err = execute(repo("ignore: x\n"), "exceptions")
		Expect(err).To(MatchError(ContainSubstring(".grype.yaml")))
	})

	It("accepts the file of this repo", func() {
		var out bytes.Buffer
		Expect(run(filepath.Join("..", ".."), []string{"exceptions"}, time.Now(), &out)).To(Succeed())
	})
})

var _ = Describe("notes", func() {
	digest := func(digit string) string { return "sha256:" + strings.Repeat(digit, 64) }
	args := []string{
		"notes", "--tag", "v0.1.0", "--image-digest", digest("1"), "--amd64-digest", digest("2"),
		"--arm64-digest", digest("3"), "--chart-digest", digest("4"),
	}
	const (
		image = "ghcr.io/opendefensecloud/gardener-extension-gpu-nvidia"
		chart = "ghcr.io/opendefensecloud/charts/gardener-extension-gpu-nvidia"
	)

	It("names the content of the release and the versions", func() {
		notes, err := execute(repo(""), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(notes).To(ContainSubstring(image + ":v0.1.0@" + digest("1")))
		Expect(notes).To(ContainSubstring(chart + ":v0.1.0@" + digest("4")))
		Expect(notes).To(ContainSubstring("extension.yaml"))
		Expect(notes).To(ContainSubstring("| Gardener, built and tested with | v1.200.3 |"))
		Expect(notes).To(ContainSubstring("| Oldest supported gardenlet | v1.200.3 |"))
		Expect(notes).To(ContainSubstring("| NVIDIA GPU Operator | v1.2.3 |"))
		Expect(notes).To(ContainSubstring("| NVIDIA driver branch | " + osversions.Driver() + " |"))
		Expect(notes).To(ContainSubstring("| Garden Linux NVIDIA installer | " + osversions.Installer() + " |"))
		Expect(notes).To(ContainSubstring(strings.Join(osversions.Supported(), ", ")))
	})

	It("is honest about what wasn't tested or scanned", func() {
		notes, err := execute(repo(""), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(notes).To(ContainSubstring("The tests of this release ran without a GPU and without a gardenlet"))
		Expect(notes).To(ContainSubstring("only covers the image of this extension, not NVIDIA's images"))
	})

	It("lists the exceptions, or says that there are none", func() {
		notes, err := execute(repo(""), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(notes).To(ContainSubstring("\nThere are no exceptions.\n"))

		notes, err = execute(repo(oneException), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(notes).To(ContainSubstring("found no known vulnerabilities in it, apart from the exceptions."))
		Expect(notes).To(ContainSubstring("\n- CVE-2027-0001 in example.com/module: Expires 2027-01-31. The vulnerable"))
		Expect(notes).NotTo(ContainSubstring("There are no exceptions."))
	})

	It("has complete commands to verify the signatures", func() {
		notes, err := execute(repo(""), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(notes).To(ContainSubstring(`cosign verify \
  --certificate-identity https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ` + image + "@" + digest("1") + ` \
  ` + chart + "@" + digest("4")))
		for _, reference := range []string{image + "@" + digest("1"), chart + "@" + digest("4"), image + "@" + digest("2"), image + "@" + digest("3")} {
			Expect(notes).To(ContainSubstring("gh attestation verify oci://" + reference + ` \
  --repo opendefensecloud/gardener-extension-gpu-nvidia \
  --cert-identity https://github.com/opendefensecloud/gardener-extension-gpu-nvidia/.github/workflows/release.yaml@refs/tags/v0.1.0`))
		}
	})

	It("lists an exception that has expired since the check in CI, because image and chart are already published", func() {
		Expect(execute(repo(strings.ReplaceAll(oneException, "2027-01-31", "2027-01-30")), args...)).To(
			ContainSubstring("\n- CVE-2027-0001 in example.com/module: Expires 2027-01-30. The vulnerable"))
	})

	It("fails for an exception without a date", func() {
		_, err := execute(repo("ignore: [{vulnerability: CVE-1, reason: Not linked.}]"), args...)
		Expect(err).To(MatchError(ContainSubstring("CVE-1: the reason has to start with")))
	})

	It("fails without a value for every flag", func() {
		for i := 1; i < len(args); i += 2 {
			withoutFlag := append(append([]string{}, args[:i]...), args[i+2:]...)
			_, err := execute(repo(""), withoutFlag...)
			Expect(err).To(MatchError(ContainSubstring(args[i])))
		}
	})

	It("fails for something that isn't a digest", func() {
		wrong := append([]string{}, args...)
		wrong[len(wrong)-1] = "sha256:4"
		_, err := execute(repo(""), wrong...)
		Expect(err).To(MatchError(ContainSubstring("--chart-digest")))
	})

	It("fails if it can't tell the version of the GPU Operator", func() {
		dir := repo("")
		Expect(os.WriteFile(filepath.Join(dir, "pkg", "gpuoperator", "gpu-operator-v1.2.4.tgz"), nil, 0o600)).To(Succeed())
		_, err := execute(dir, args...)
		Expect(err).To(MatchError(ContainSubstring("gpu-operator-*.tgz")))
	})

	It("fails if it can't tell the version of Gardener", func() {
		dir := repo("")
		Expect(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("require github.com/gardener/gardener/pkg/apis v1.200.4\n"), 0o600)).To(Succeed())
		_, err := execute(dir, args...)
		Expect(err).To(MatchError(And(ContainSubstring("go.mod"), ContainSubstring("github.com/gardener/gardener"))))
	})

	It("works in this repo", func() {
		var out bytes.Buffer
		Expect(run(filepath.Join("..", ".."), args, time.Now(), &out)).To(Succeed())
		Expect(out.String()).To(MatchRegexp(`\| Gardener, built and tested with \| v\d+\.\d+\.\d+ \|`))
		Expect(out.String()).To(MatchRegexp(`\| NVIDIA GPU Operator \| v\d+\.\d+\.\d+ \|`))
	})
})

var _ = Describe("the command", func() {
	It("explains itself if it gets no or an unknown task", func() {
		for _, args := range [][]string{nil, {"nots"}} {
			_, err := execute(repo(""), args...)
			Expect(err).To(MatchError(ContainSubstring("exceptions or notes")))
		}
	})
})
