// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	installerPath  = "/gardenlinux/gardenlinux-nvidia-installer/1.2.3/versions.yaml"
	repositoryName = "gardenlinux/gardenlinux-nvidia-installer/1.2.3/driver"
)

// packagesPath returns the path of the package index of a Garden Linux version.
func packagesPath(osVersion string) string {
	return "/gardenlinux/dists/" + osVersion + "/main/binary-amd64/Packages.gz"
}

// manifestPath returns the path of the manifest of the driver image for a kernel.
func manifestPath(kernel string) string {
	return "/v2/" + repositoryName + "/manifests/999-" + kernel + "-cloud-amd64-gardenlinux0"
}

// digestOf returns the digest of a manifest.
func digestOf(manifest string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest)))
}

// packageIndex returns a Packages.gz with the given kernel, between packages with similar names.
func packageIndex(kernel string) string {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := fmt.Fprintf(writer, `Package: linux-image-6.0.1-cloud-amd64
Version: 6.0.1-1gl0
Depends: linux-modules-6.0.1-cloud-amd64 (= 6.0.1-1gl0)

Package: linux-image-amd64
Version: 6.0.2-1gl0
Depends: linux-base-amd64 (= 6.0.2-1gl0), linux-image-6.0.2-amd64 (= 6.0.2-1gl0)

Package: linux-image-cloud-amd64
Source: linux
Version: %[1]s-1gl0~bp2150
Architecture: amd64
Depends: linux-base-cloud-amd64 (= %[1]s-1gl0~bp2150), linux-image-%[1]s-cloud-amd64 (= %[1]s-1gl0~bp2150)
Description: Linux for x86-64 cloud (meta-package)
 This package depends on the latest Linux kernel and modules.

Package: linux-image-cloud-amd64-dbg
Version: 6.0.3-1gl0
Depends: linux-base-cloud-amd64 (= 6.0.3-1gl0), linux-image-6.0.3-cloud-amd64-dbg (= 6.0.3-1gl0)
`, kernel)
	Expect(err).NotTo(HaveOccurred())
	Expect(writer.Close()).To(Succeed())
	return buffer.String()
}

// fakeSite answers with fixed bodies by path, and with 404 for any other path.
type fakeSite struct {
	*httptest.Server
	bodies map[string]string
	// failures are status codes to answer with first, before the bodies.
	failures []int
	// requests are the paths that were asked for.
	requests []string
}

func newFakeSite(bodies map[string]string) *fakeSite {
	site := &fakeSite{bodies: bodies}
	site.Server = httptest.NewServer(site)
	DeferCleanup(site.Close)
	return site
}

func (s *fakeSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests = append(s.requests, r.URL.Path)
	if len(s.failures) > 0 {
		w.WriteHeader(s.failures[0])
		s.failures = s.failures[1:]
		return
	}
	body, found := s.bodies[r.URL.Path]
	if !found {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

// newFakeRegistry is a fakeSite that wants an anonymous token and Accept headers, as ghcr.io does.
func newFakeRegistry(manifests map[string]string) *fakeSite {
	site := newFakeSite(manifests)
	site.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") != "repository:"+repositoryName+":pull" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"token":"anonymous"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer anonymous" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		accept := strings.Join(r.Header.Values("Accept"), ",")
		for _, mediaType := range []string{
			"application/vnd.oci.image.index.v1+json",
			"application/vnd.oci.image.manifest.v1+json",
			"application/vnd.docker.distribution.manifest.list.v2+json",
			"application/vnd.docker.distribution.manifest.v2+json",
		} {
			if !strings.Contains(accept, mediaType) {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
		}
		site.ServeHTTP(w, r)
	})
	return site
}

var _ = Describe("the generator", func() {
	var (
		installer, packages, registry *fakeSite
		from                          sources
		file                          string
		output                        *bytes.Buffer
	)

	// before is the list before the generator runs, with an outdated entry.
	const before = `installer: "1.2.3"
driver: "999"
versions:
- os: 2150.0.0
  kernel: 5.0.0
  digest: sha256:old
`

	BeforeEach(func() {
		delays := fetch.RetryDelays
		fetch.RetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
		DeferCleanup(func() { fetch.RetryDelays = delays })

		installer = newFakeSite(map[string]string{
			installerPath: "os_versions:\n- 2150.10.0\n- 2150.9.0\n- 2150.8.0\n- '1877.30'\ncpu_arch:\n- amd64\n",
		})
		packages = newFakeSite(map[string]string{
			packagesPath("2150.10.0"): packageIndex("6.18.10"),
			packagesPath("2150.9.0"):  packageIndex("6.18.9"),
			packagesPath("2150.8.0"):  packageIndex("6.18.8"),
		})
		registry = newFakeRegistry(map[string]string{
			manifestPath("6.18.10"): "manifest 10",
			manifestPath("6.18.8"):  "manifest 8",
		})
		from = sources{installer: installer.URL, packages: packages.URL, registry: registry.URL}

		file = filepath.Join(GinkgoT().TempDir(), "versions.yaml")
		Expect(os.WriteFile(file, []byte(before), 0o600)).To(Succeed())
		output = &bytes.Buffer{}
	})

	Describe("without --check", func() {
		It("lists the 2150 versions that have an image", func(ctx SpecContext) {
			Expect(run(ctx, from, file, false, output)).To(Succeed())

			content, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(HavePrefix("# SPDX-FileCopyrightText: "))
			Expect(osversions.Parse(content)).To(Equal(osversions.List{
				Installer: "1.2.3",
				Driver:    "999",
				Versions: []osversions.Version{
					{OS: "2150.10.0", Kernel: "6.18.10", Digest: digestOf("manifest 10")},
					{OS: "2150.8.0", Kernel: "6.18.8", Digest: digestOf("manifest 8")},
				},
			}))
			Expect(packages.requests).To(HaveLen(3), "it must not look for 1877.30")
		})

		It("says which version it left out", func(ctx SpecContext) {
			Expect(run(ctx, from, file, false, output)).To(Succeed())
			Expect(output.String()).To(ContainSubstring("2150.9.0"))
			Expect(output.String()).NotTo(ContainSubstring("2150.8.0"))
		})

		It("tries again if a server is overloaded", func(ctx SpecContext) {
			installer.failures = []int{http.StatusTooManyRequests}
			packages.failures = []int{http.StatusServiceUnavailable, http.StatusBadGateway}
			registry.failures = []int{http.StatusTooManyRequests, http.StatusInternalServerError}

			Expect(run(ctx, from, file, false, output)).To(Succeed())
			Expect(installer.requests).To(HaveLen(2))
			Expect(packages.requests).To(HaveLen(5))
			Expect(registry.requests).To(HaveLen(5))
		})

		DescribeTable("keeps the file if the list can't be complete",
			func(ctx SpecContext, breakIt func(), message string) {
				breakIt()
				Expect(run(ctx, from, file, false, output)).To(MatchError(ContainSubstring(message)))
				Expect(os.ReadFile(file)).To(Equal([]byte(before)))
			},
			Entry("the registry doesn't recover", func() { registry.failures = []int{503, 503, 503} }, "503"),
			Entry("the registry refuses to answer", func() { registry.failures = []int{403} }, "403"),
			Entry("the registry can't be reached", func() { registry.Close() }, "refused"),
			Entry("an OS version has no package index", func() { delete(packages.bodies, packagesPath("2150.9.0")) }, "2150.9.0"),
			Entry("a package index has no kernel", func() {
				packages.bodies[packagesPath("2150.9.0")] = packageIndex("")
			}, "2150.9.0"),
			Entry("the installer release doesn't exist", func() { clear(installer.bodies) }, "1.2.3"),
			Entry("an OS version isn't one", func() {
				installer.bodies[installerPath] = "os_versions:\n- '2150.10.0/main/binary-amd64/Packages.gz#@user'\n"
			}, "isn't a version of Garden Linux"),
			Entry("no version has an image", func() { clear(registry.bodies) }, "no driver image"),
		)
	})

	Describe("with --check", func() {
		list := func(versions ...osversions.Version) {
			GinkgoHelper()
			Expect(os.WriteFile(file, render(osversions.List{Installer: "1.2.3", Driver: "999", Versions: versions}), 0o600)).To(Succeed())
		}
		good10 := osversions.Version{OS: "2150.10.0", Kernel: "6.18.10", Digest: digestOf("manifest 10")}
		good8 := osversions.Version{OS: "2150.8.0", Kernel: "6.18.8", Digest: digestOf("manifest 8")}
		noImage := osversions.Version{OS: "2150.9.0", Kernel: "6.18.9", Digest: digestOf("manifest 9")}
		otherDigest := osversions.Version{OS: "2150.8.0", Kernel: "6.18.8", Digest: digestOf("manifest 7")}

		It("succeeds and changes nothing if every image is there", func(ctx SpecContext) {
			list(good10, good8)
			content, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())

			Expect(run(ctx, from, file, true, output)).To(Succeed())
			Expect(os.ReadFile(file)).To(Equal(content))
			Expect(registry.requests).To(ConsistOf(manifestPath("6.18.10"), manifestPath("6.18.8")))
		})

		It("names every entry without an image or with another digest", func(ctx SpecContext) {
			list(good10, noImage, otherDigest)
			Expect(run(ctx, from, file, true, output)).To(MatchError(And(
				MatchRegexp(`(?m)^2150\.9\.0: .*999-6\.18\.9-cloud-amd64-gardenlinux0 is missing$`),
				MatchRegexp(`(?m)^2150\.8\.0: .*`+digestOf("manifest 8")+`.*`+digestOf("manifest 7")),
				Not(ContainSubstring("2150.10.0")),
			)))
		})

		DescribeTable("doesn't call an image missing if the registry can't tell",
			func(ctx SpecContext, breakIt func(), message string) {
				list(good10, good8)
				breakIt()
				Expect(run(ctx, from, file, true, output)).To(MatchError(And(
					ContainSubstring(message),
					Not(ContainSubstring("missing")),
				)))
			},
			Entry("it doesn't recover", func() { registry.failures = []int{503, 503, 503} }, "503"),
			Entry("it can't be reached", func() { registry.Close() }, "refused"),
		)

		It("still names the missing image if the registry fails later", func(ctx SpecContext) {
			list(good10, noImage, good8)
			handler := registry.Config.Handler
			registry.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == manifestPath("6.18.8") {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				handler.ServeHTTP(w, r)
			})
			Expect(run(ctx, from, file, true, output)).To(MatchError(And(
				MatchRegexp(`(?m)^2150\.9\.0: .* is missing$`),
				ContainSubstring("502"),
			)))
		})
	})

	// The generator embeds the file that it reads, so a typo is in both.
	It("reports a typo in the file instead of crashing", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		broken := filepath.Join(dir, listFile)
		Expect(os.MkdirAll(filepath.Dir(broken), 0o700)).To(Succeed())
		Expect(os.WriteFile(broken, []byte("instaler: 1.2.3"), 0o600)).To(Succeed())

		original, err := filepath.Abs(filepath.Join("..", "..", listFile))
		Expect(err).NotTo(HaveOccurred())
		overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{original: broken}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "overlay.json"), overlay, 0o600)).To(Succeed())
		generator := filepath.Join(dir, "osversions")
		built, err := exec.CommandContext(ctx, "go", "build", "-overlay", filepath.Join(dir, "overlay.json"), "-o", generator, ".").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(built))

		cmd := exec.CommandContext(ctx, generator, "--check")
		cmd.Dir = dir
		printed, err := cmd.CombinedOutput()
		Expect(err).To(HaveOccurred())
		Expect(string(printed)).To(And(ContainSubstring("instaler"), Not(ContainSubstring("panic"))))
	})

	It("fails if the file can't be read", func(ctx SpecContext) {
		Expect(run(ctx, from, file+".gone", true, output)).To(MatchError(os.ErrNotExist))
	})
})
