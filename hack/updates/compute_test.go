// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const repoRoot = "../.."

var (
	now = time.Date(2030, 1, 10, 0, 0, 0, 0, time.UTC)
	old = now.Add(-72 * time.Hour)
	// young is too young for an update.
	young = now.Add(-47 * time.Hour)
)

// world is a copy of the files in this repo, with fake servers and commands around it.
type world struct {
	checkout
	// bodies are the answers of all servers by path. Any other path leads to 404.
	bodies map[string]string
	// effects are what the commands do. Those without one do nothing.
	effects map[string]func() (string, error)
	// commands are the commands that ran, except for git.
	commands []string
}

func newWorld() *world {
	GinkgoHelper()
	delays := fetch.RetryDelays
	fetch.RetryDelays = nil
	DeferCleanup(func() { fetch.RetryDelays = delays })

	w := &world{bodies: map[string]string{}, effects: map[string]func() (string, error){}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, found := w.bodies[request.URL.Path]
		if !found {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write([]byte(body))
	}))
	DeferCleanup(server.Close)
	w.checkout = checkout{
		dir: GinkgoT().TempDir(),
		now: now,
		from: sources{
			dockerAuth:     server.URL + "/docker",
			dockerRegistry: server.URL + "/docker",
			github:         server.URL + "/github",
			githubAPI:      server.URL + "/api",
			githubRaw:      server.URL + "/raw",
			goDownloads:    server.URL + "/go",
			goProxy:        server.URL + "/proxy",
			kubernetes:     server.URL + "/k8s",
			nvidiaCharts:   server.URL + "/charts",
			nvidiaDocs:     server.URL + "/docs",
		},
		run: func(ctx context.Context, dir, name string, args ...string) (string, error) {
			if name == "git" {
				return runCommand(ctx, dir, name, args...)
			}
			command := strings.Join(append([]string{name}, args...), " ")
			w.commands = append(w.commands, command)
			if effect := w.effects[command]; effect != nil {
				return effect()
			}
			return "", nil
		},
	}
	w.bodies["/docker/token"] = `{"token":"anonymous"}`

	// With the real files, a test fails as soon as somebody changes a text that the updates look for.
	for _, kind := range kinds {
		for _, pattern := range append(kind.files, "go.mod") {
			files, err := filepath.Glob(filepath.Join(repoRoot, pattern))
			Expect(err).NotTo(HaveOccurred())
			Expect(files).To(HaveLen(1), pattern)
			name, err := filepath.Rel(repoRoot, files[0])
			Expect(err).NotTo(HaveOccurred())
			content, err := os.ReadFile(files[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(os.MkdirAll(filepath.Dir(filepath.Join(w.dir, name)), 0o755)).To(Succeed())
			Expect(w.write(name, string(content))).To(Succeed())
		}
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "--all"}} {
		_, err := runCommand(context.Background(), w.dir, "git", args...)
		Expect(err).NotTo(HaveOccurred())
	}
	return w
}

// compute runs one check the way the workflow does. It returns the result and the changed files.
func (w *world) compute(ctx context.Context, name string) (update, map[string]string) {
	GinkgoHelper()
	out := GinkgoT().TempDir()
	Expect(compute(ctx, w.checkout, name, out, GinkgoWriter)).To(Succeed())
	content, err := os.ReadFile(filepath.Join(out, resultFile))
	Expect(err).NotTo(HaveOccurred())
	var result update
	Expect(json.Unmarshal(content, &result)).To(Succeed())
	// This also checks that the pull request may change all of these files.
	changed, err := readFiles(filepath.Join(out, filesDir), kinds[name])
	Expect(err).NotTo(HaveOccurred())
	files := map[string]string{}
	for file, content := range changed {
		files[file] = string(content)
	}
	return result, files
}

// must returns what a pattern matches in one of the files.
func (w *world) must(file, pattern string) string {
	GinkgoHelper()
	text, err := w.find(file, regexp.MustCompile(pattern))
	Expect(err).NotTo(HaveOccurred())
	return text
}

func releasesJSON(releases ...githubRelease) string {
	GinkgoHelper()
	content, err := json.Marshal(releases)
	Expect(err).NotTo(HaveOccurred())
	return string(content)
}

func digestOf(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// bump returns a version with a higher number at a position, and zeros after it.
func bump(text string, position int) string {
	GinkgoHelper()
	v, ok := parseVersion(text)
	Expect(ok).To(BeTrue(), text)
	v[position]++
	for i := position + 1; i < len(v); i++ {
		v[i] = 0
	}
	prefix := ""
	if strings.HasPrefix(text, "v") {
		prefix = "v"
	}
	return fmt.Sprintf("%s%d.%d.%d", prefix, v[0], v[1], v[2])
}

var _ = Describe("newest", func() {
	DescribeTable("finds", func(expected string, releases ...release) {
		Expect(checkout{now: now}.newest("v1.9.0", releases, func(v version) bool { return v[0] == 1 })).To(Equal(expected))
	},
		Entry("the highest number", "v1.10.0", release{"v1.9.1", old}, release{"v1.10.0", old}, release{"v1.9.9", old}),
		Entry("the last one that is old enough", "v1.10.0", release{"v1.10.1", young}, release{"v1.10.0", old}),
		Entry("one without a date", "v1.10.0", release{version: "v1.10.0"}),
		Entry("no pre-release and nothing else with a suffix", "v1.9.0", release{"v1.10.0-rc.1", old}, release{"v1.10", old}, release{"dockerfile/1.10.0", old}),
		Entry("none that doesn't fit", "v1.9.0", release{"v2.0.0", old}),
		Entry("no older one", "v1.9.0", release{"v1.8.0", old}),
		Entry("nothing in an empty list", "v1.9.0"),
	)

	It("fails if the current version is none", func() {
		_, err := checkout{now: now}.newest("main", nil, nil)
		Expect(err).To(MatchError(ContainSubstring("main")))
	})
})

var _ = Describe("replace", func() {
	It("replaces a version everywhere, but not as a part of another one", func() {
		c := checkout{dir: GinkgoT().TempDir()}
		Expect(c.write("file", "1.2.3 v1.2.3-dev 1.2.3. 1.2.30 1.2.3.4 11.2.3 0.1.2.3 1.2.3")).To(Succeed())
		Expect(c.replace("file", "1.2.3", "1.3.0")).To(Succeed())
		Expect(c.read("file")).To(Equal("1.3.0 v1.3.0-dev 1.3.0. 1.2.30 1.2.3.4 11.2.3 0.1.2.3 1.3.0"))
	})

	It("fails if the text isn't there", func() {
		c := checkout{dir: GinkgoT().TempDir()}
		Expect(c.write("file", "1.2.30")).To(Succeed())
		Expect(c.replace("file", "1.2.3", "1.3.0")).To(MatchError(ContainSubstring(`file doesn't contain "1.2.3"`)))
	})
})

var _ = Describe("compute", func() {
	var w *world

	BeforeEach(func() {
		w = newWorld()
	})

	It("runs for every update in the workflow", func() {
		content, err := os.ReadFile(filepath.Join(repoRoot, ".github/workflows/updates.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var workflow struct {
			Jobs struct {
				Compute struct {
					Strategy struct{ Matrix struct{ Name []string } }
				}
			}
		}
		Expect(yaml.Unmarshal(content, &workflow)).To(Succeed())
		Expect(workflow.Jobs.Compute.Strategy.Matrix.Name).To(ConsistOf(slices.Collect(maps.Keys(kinds))))
	})

	It("knows its updates", func(ctx SpecContext) {
		Expect(compute(ctx, w.checkout, "helm", "", GinkgoWriter)).To(MatchError(ContainSubstring("helm")))
	})

	It("saves why a check failed", func(ctx SpecContext) {
		out := GinkgoT().TempDir()
		Expect(compute(ctx, w.checkout, "gpu-operator", out, GinkgoWriter)).NotTo(Succeed())
		Expect(os.ReadFile(filepath.Join(out, resultFile))).To(ContainSubstring("/charts/index.yaml: not found"))
	})

	Describe("the GPU Operator", func() {
		const command = "go test ./pkg/gpuoperator -update"
		var current, next, nfd, archive string

		index := func(digest string, created time.Time) string {
			return fmt.Sprintf(`entries:
  gpu-operator:
  - {version: %q, created: %q, digest: %q}
  - {version: %q, created: "2020-01-01T00:00:00Z", digest: "1"}
  other:
  - {version: v99.0.0, created: "2020-01-01T00:00:00Z", digest: "2"}
`, next, created.Format(time.RFC3339), digest, current)
		}

		BeforeEach(func() {
			current = w.must("pkg/gpuoperator/render.go", `gpu-operator-(v\S+)\.tgz`)
			next = bump(current, 1)
			nfd = w.must("NOTICE.md", `node-feature-discovery\) \| (\S+) \|`)
			archive = tgz(map[string]string{
				"gpu-operator/Chart.yaml":                               "version: " + next,
				"gpu-operator/charts/node-feature-discovery/Chart.yaml": "version: " + bump(nfd, 1),
			})
			w.bodies["/charts/index.yaml"] = index(digestOf(archive), old)
			w.bodies["/charts/charts/gpu-operator-"+next+".tgz"] = archive
		})

		It("replaces the chart and everything that names it", func(ctx SpecContext) {
			result, files := w.compute(ctx, "gpu-operator")
			Expect(result.Versions).To(Equal("GPU Operator " + next))
			Expect(result.Title).To(Equal("feat: update the GPU Operator to " + next))
			Expect(result.Body).To(And(ContainSubstring("from "+current+" to "+next), ContainSubstring(nfd+" before, "+bump(nfd, 1)+" now"), Not(ContainSubstring("WARNING"))))
			Expect(result.Deleted).To(ConsistOf("pkg/gpuoperator/gpu-operator-" + current + ".tgz"))
			Expect(w.commands).To(ConsistOf(command))

			Expect(files).To(HaveLen(4))
			Expect(files["pkg/gpuoperator/gpu-operator-"+next+".tgz"]).To(Equal(archive))
			Expect(files["pkg/gpuoperator/render.go"]).To(ContainSubstring("//go:embed gpu-operator-" + next + ".tgz\n"))
			Expect(files["pkg/gpuoperator/render_test.go"]).To(ContainSubstring(`const archiveSHA256 = "` + digestOf(archive) + `"`))
			Expect(files["NOTICE.md"]).To(And(Not(ContainSubstring(current)), Not(ContainSubstring(nfd)), ContainSubstring("v"+bump(nfd, 1)+"/LICENSE")))
		})

		It("says if the tests fail", func(ctx SpecContext) {
			w.effects[command] = func() (string, error) { return "", errors.New("exit status 1") }
			result, files := w.compute(ctx, "gpu-operator")
			Expect(result.Body).To(ContainSubstring("fails with this version"))
			Expect(files).NotTo(BeEmpty())
		})

		It("waits until the chart is old enough", func(ctx SpecContext) {
			w.bodies["/charts/index.yaml"] = index(digestOf(archive), young)
			result, files := w.compute(ctx, "gpu-operator")
			Expect(result).To(BeZero())
			Expect(files).To(BeEmpty())
		})

		DescribeTable("fails and changes nothing", func(ctx SpecContext, breakIt func(), message string) {
			breakIt()
			Expect(compute(ctx, w.checkout, "gpu-operator", "", GinkgoWriter)).To(MatchError(ContainSubstring(message)))
			output, err := runCommand(ctx, w.dir, "git", "ls-files", "--modified", "--others")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(BeEmpty())
		},
			Entry("if the archive isn't the published one", func() { w.bodies["/charts/index.yaml"] = index(digestOf("other"), old) }, digestOf("other")),
			Entry("if the index has no digest", func() { w.bodies["/charts/index.yaml"] = index("", old) }, "no SHA-256 digest"),
			Entry("if the index has no chart", func() { w.bodies["/charts/index.yaml"] = "entries: {}" }, "no chart gpu-operator"),
			Entry("if the archive is missing", func() { delete(w.bodies, "/charts/charts/gpu-operator-"+next+".tgz") }, "not found"),
		)
	})

	Describe("the driver", func() {
		const command = "go run ./hack/osversions"
		var (
			list         osversions.List
			next         string
			newOS, oldOS string
		)
		installer := func(version, osVersions, drivers string) {
			w.bodies["/raw/"+installerRepository+"/"+version+"/versions.yaml"] = fmt.Sprintf("os_versions: [%s]\nnvidia_drivers: [%s]\n", osVersions, drivers)
		}

		BeforeEach(func() {
			var err error
			list, err = w.osVersions()
			Expect(err).NotTo(HaveOccurred())
			next = bump(list.Installer, 1)
			newOS = bump(list.Versions[0].OS, 1)
			oldOS = list.Versions[len(list.Versions)-1].OS

			w.bodies["/api/repos/"+installerRepository+"/releases"] = releasesJSON(
				githubRelease{Tag: bump(next, 1), PublishedAt: old, Draft: true},
				githubRelease{Tag: bump(next, 2), PublishedAt: old, Prerelease: true},
				githubRelease{Tag: next, PublishedAt: old},
				githubRelease{Tag: list.Installer, PublishedAt: old},
			)
			w.bodies["/docs/datacenter/tesla/drivers/releases.json"] = `{"990": {"type": "production branch"}, "980": {"type": "lts branch"}, "` + list.Driver + `": {"type": "lts branch"}}`
			installer(list.Installer, oldOS, list.Driver+".1.1")
			installer(next, newOS, "990.1.1, "+list.Driver+".2.2")
			w.effects[command] = func() (string, error) {
				content, err := w.read(osVersionsFile)
				Expect(err).NotTo(HaveOccurred())
				Expect(content).To(ContainSubstring(fmt.Sprintf("installer: %q", next)))
				content = strings.Replace(content, "- os: "+list.Versions[0].OS+"\n", "- os: "+newOS+"\n  kernel: 9.9.9\n  digest: sha256:9\n- os: "+list.Versions[0].OS+"\n", 1)
				content = content[:strings.Index(content, "- os: "+oldOS+"\n")]
				return "2150.99.0: left out, because there is no image x\n", w.write(osVersionsFile, content)
			}
		})

		It("takes the installer and the new list", func(ctx SpecContext) {
			result, files := w.compute(ctx, "driver")
			Expect(result.Versions).To(Equal("installer " + next))
			Expect(result.Notes).To(BeEmpty(), "990 has no long-term support, and nobody offers 980")
			Expect(result.Body).To(And(
				ContainSubstring(list.Driver+".1.1 before, "+list.Driver+".2.2 now"),
				ContainSubstring("**New Garden Linux versions:** "+newOS+"\n"),
				ContainSubstring("**No longer on the list:** "+oldOS+"\n"),
				ContainSubstring("- 2150.99.0: left out"),
				ContainSubstring("compare/"+list.Installer+"..."+next),
			))
			Expect(w.commands).To(Equal([]string{command, "go test ./pkg/gpuoperator -update"}))

			Expect(files).To(HaveLen(6))
			Expect(files["README.md"]).To(And(ContainSubstring("version: "+newOS), Not(ContainSubstring(list.Versions[0].OS))))
			Expect(files["example/shoot.yaml"]).To(ContainSubstring("version: " + newOS))
			Expect(files["pkg/osversions/osversions_test.go"]).To(And(
				ContainSubstring(fmt.Sprintf("Installer()).To(Equal(%q))", next)),
				ContainSubstring(fmt.Sprintf("Supported()[0]).To(Equal(%q))", newOS)),
				Not(ContainSubstring(fmt.Sprintf("%q", list.Versions[0].OS))),
			))
			Expect(files["pkg/gpuoperator/render_test.go"]).To(ContainSubstring("gardenlinux-nvidia-installer/" + next + `"`))
			Expect(files["NOTICE.md"]).To(ContainSubstring("gardenlinux-nvidia-installer) " + next + " |"))
		})

		It("never leaves the branch, and says if it must", func(ctx SpecContext) {
			installer(next, newOS, "990.1.1")
			result, files := w.compute(ctx, "driver")
			Expect(result.Versions).To(BeEmpty())
			Expect(result.Notes).To(ConsistOf(ContainSubstring("Installer " + next + "](https://github.com/" + installerRepository + "/releases/tag/" + next + ") has no driver of branch " + list.Driver)))
			Expect(files).To(BeEmpty())
		})

		It("takes the newest installer that has the branch", func(ctx SpecContext) {
			without := bump(next, 1)
			w.bodies["/api/repos/"+installerRepository+"/releases"] = releasesJSON(
				githubRelease{Tag: without, PublishedAt: old}, githubRelease{Tag: next, PublishedAt: old}, githubRelease{Tag: bump(list.Installer, 2), PublishedAt: old})
			installer(without, newOS, "990.1.1")
			result, files := w.compute(ctx, "driver")
			Expect(result.Versions).To(Equal("installer " + next))
			Expect(result.Notes).To(ConsistOf(ContainSubstring("Installer " + without + "]")))
			Expect(files).NotTo(BeEmpty())
		})

		It("reports a newer branch with long-term support and a newer major version of Garden Linux", func(ctx SpecContext) {
			w.bodies["/api/repos/"+installerRepository+"/releases"] = releasesJSON(githubRelease{Tag: list.Installer, PublishedAt: old})
			installer(list.Installer, oldOS+", 9000.1.0, '1877.30'", "990.1.1, 980.1.1, "+list.Driver+".1.1")
			result, files := w.compute(ctx, "driver")
			Expect(result.Versions).To(BeEmpty())
			Expect(result.Notes).To(ConsistOf(ContainSubstring("has the driver 980.1.1"), ContainSubstring("supports Garden Linux 9000")))
			Expect(files).To(BeEmpty())
		})

		It("still updates if NVIDIA's list of branches is broken", func(ctx SpecContext) {
			w.bodies["/docs/datacenter/tesla/drivers/releases.json"] = "<html>"
			result, files := w.compute(ctx, "driver")
			Expect(result.Notes).To(ConsistOf(ContainSubstring("can't be read")))
			Expect(files).NotTo(BeEmpty())
		})

		It("fails if the list can't be generated", func(ctx SpecContext) {
			w.effects[command] = func() (string, error) { return "", errors.New("no driver image") }
			Expect(compute(ctx, w.checkout, "driver", "", GinkgoWriter)).To(MatchError("no driver image"))
		})
	})

	Describe("Gardener", func() {
		var current, next, currentGo, get string

		BeforeEach(func() {
			current = w.must("go.mod", `gardener/gardener (v\S+)`)
			next = bump(current, 1)
			currentGo = w.must("go.mod", `(?m)^go (\S+)$`)
			w.bodies["/api/repos/gardener/gardener/releases"] = releasesJSON(
				githubRelease{Tag: bump(next, 2), PublishedAt: young}, githubRelease{Tag: next, PublishedAt: old}, githubRelease{Tag: current, PublishedAt: old})
			w.bodies["/proxy/github.com/gardener/gardener/@v/"+next+".mod"] = "module x\n\nreplace github.com/gardener/gardener/pkg/apis => ./pkg/apis\n"
			get = fmt.Sprintf("go get github.com/gardener/gardener@%[1]s github.com/gardener/gardener/pkg/apis@%[1]s", next)
			w.effects[get] = func() (string, error) { return "", w.replace("go.mod", current, next) }
		})

		It("takes the library and raises the oldest gardenlet", func(ctx SpecContext) {
			result, files := w.compute(ctx, "gardener")
			Expect(result.Versions).To(Equal("Gardener " + next))
			Expect(result.Title).To(HavePrefix("feat!: "))
			Expect(result.Body).To(ContainSubstring("refuse every gardenlet older than " + next))
			Expect(w.commands).To(Equal([]string{get, "go mod tidy"}))
			Expect(files).To(HaveLen(3))
			Expect(files["README.md"]).To(And(ContainSubstring("gardenlet "+next+" or newer"), Not(ContainSubstring(current))))
			Expect(files[gardenletFile]).To(And(ContainSubstring(`(semver "`+next+`")`), Not(ContainSubstring(current))))
			Expect(result.Body).NotTo(Or(ContainSubstring("Gardener replaces"), ContainSubstring("WARNING")))
		})

		It("says which modules Gardener replaces", func(ctx SpecContext) {
			w.bodies["/proxy/github.com/gardener/gardener/@v/"+next+".mod"] = `module x

require a.example/b v1.0.0

replace github.com/gardener/gardener/pkg/apis => ./pkg/apis

replace go.yaml.in/yaml/v4 => go.yaml.in/yaml/v4 v4.0.0-rc.2

replace (
	a.example/b v1.0.0 => c.example/d v1.2.3
)
`
			result, _ := w.compute(ctx, "gardener")
			Expect(result.Body).To(ContainSubstring("replaces `go.yaml.in/yaml/v4` with `go.yaml.in/yaml/v4 v4.0.0-rc.2`, `a.example/b v1.0.0` with `c.example/d v1.2.3`, which"))
		})

		Describe("if go mod tidy fails", func() {
			const (
				moved  = "go: finding module for package x/b\ngo: ours/pkg imports\n\tx/b: module x@latest found (v2.0.0), but does not contain package x/b\n"
				broken = "go: ours/pkg imports\n\tx/z tested by\n\tx/z.test imports\n\tx/c: x@v2.0.0: reading https://proxy/x/@v/v2.0.0.mod: 502 Bad Gateway\n"
			)
			// failing makes the command fail. With -e, it usually succeeds.
			failing := func(output, forcedOutput string, forcedErr error) {
				w.effects["go mod tidy"] = func() (string, error) { return output, errors.New("go mod tidy: exit status 1") }
				w.effects["go mod tidy -e"] = func() (string, error) { return forcedOutput, forcedErr }
			}

			It("still proposes a version that has moved a package that we import", func(ctx SpecContext) {
				output := moved + strings.ReplaceAll(moved, "x/b", "x/a") + strings.ReplaceAll(moved, "ours/pkg", "ours/other")
				failing(output, output, nil)
				result, files := w.compute(ctx, "gardener")
				Expect(w.commands).To(Equal([]string{get, "go mod tidy", "go mod tidy -e"}))
				Expect(result.Body).To(And(ContainSubstring("Our code doesn't fit this version yet"), ContainSubstring(
					"~~~~\nx/a: module x@latest found (v2.0.0), but does not contain package x/a\nx/b: module x@latest found (v2.0.0), but does not contain package x/b\n~~~~")))
				Expect(files).To(HaveLen(3))
			})

			DescribeTable("fails for any other reason, because modules could be missing", func(ctx SpecContext, output, forcedOutput string, forcedErr error) {
				failing(output, forcedOutput, forcedErr)
				Expect(compute(ctx, w.checkout, "gardener", "", GinkgoWriter)).To(MatchError(ContainSubstring("go mod tidy: exit status 1")))
			},
				Entry("such as a download", broken, broken, nil),
				Entry("such as a download that works the next time", broken, "", nil),
				Entry("such as a download, even if a package has moved as well", moved+broken, moved+broken, nil),
				Entry("if not even -e helps", moved, moved, errors.New("exit status 1")),
			)
		})

		DescribeTable("takes a newer Go with the newest patch that has an image", func(ctx SpecContext, images []int, patch int) {
			minor := bump(currentGo, 1)
			version := func(patch int) string { return strings.TrimSuffix(minor, "0") + fmt.Sprint(patch) }
			w.effects["go mod tidy"] = func() (string, error) {
				return "", w.replace("go.mod", "go "+currentGo+"\n", "go "+version(3)+"\n")
			}
			w.bodies["/go/dl/"] = fmt.Sprintf(`[{"version": "go%s"}, {"version": "go%s"}]`, version(5), currentGo)
			for _, patch := range images {
				w.bodies["/docker/v2/library/golang/manifests/"+version(patch)] = "manifest " + fmt.Sprint(patch)
			}
			if patch == 0 {
				Expect(compute(ctx, w.checkout, "gardener", "", GinkgoWriter)).To(MatchError(ContainSubstring("no image golang:" + version(3))))
				return
			}
			_, files := w.compute(ctx, "gardener")
			Expect(files["go.mod"]).To(ContainSubstring("\ngo " + version(patch) + "\n"))
			Expect(files["Dockerfile"]).To(ContainSubstring("golang:" + version(patch) + "@sha256:" + digestOf("manifest "+fmt.Sprint(patch)) + " AS builder"))
		},
			Entry("which is newer than the one that Gardener asks for", []int{3, 5}, 5),
			Entry("which is the one that Gardener asks for", []int{3}, 3),
			Entry("and fails if there is none", nil, 0),
		)
	})

	Describe("Go", func() {
		var current, next string

		BeforeEach(func() {
			current = w.must("go.mod", `(?m)^go (\S+)$`)
			next = bump(current, 2)
			w.bodies["/go/dl/"] = fmt.Sprintf(`[{"version": "go%s"}, {"version": "go%s"}]`, bump(current, 1), next)
			w.bodies["/docker/v2/library/golang/manifests/"+next] = "manifest"
		})

		It("takes the newest patch", func(ctx SpecContext) {
			result, files := w.compute(ctx, "go")
			Expect(result.Versions).To(Equal("Go " + next))
			Expect(files).To(HaveLen(2))
			Expect(files["go.mod"]).To(ContainSubstring("\ngo " + next + "\n"))
			Expect(files["Dockerfile"]).To(ContainSubstring("golang:" + next + "@sha256:" + digestOf("manifest") + " AS builder"))
		})

		It("waits for the image", func(ctx SpecContext) {
			delete(w.bodies, "/docker/v2/library/golang/manifests/"+next)
			result, files := w.compute(ctx, "go")
			Expect(result).To(Equal(update{Waiting: true}))
			Expect(files).To(BeEmpty())
		})

		It("says if our minor version gets no fixes any more", func(ctx SpecContext) {
			w.bodies["/go/dl/"] = fmt.Sprintf(`[{"version": "go%s"}]`, bump(current, 1))
			result, _ := w.compute(ctx, "go")
			Expect(result.Notes).To(ConsistOf(ContainSubstring("gets no fixes any more")))
			Expect(result.Waiting).To(BeTrue())
		})
	})

	Describe("the tools", func() {
		tool := func(variable string) string { return w.must(toolsFile, `(?m)^`+variable+`=(\S+)$`) }
		useClientGo := func(minor int) {
			GinkgoHelper()
			line := w.must("go.mod", `(k8s\.io/client-go v0\.\d+\.\d+)`)
			Expect(w.replace("go.mod", line, fmt.Sprintf("k8s.io/client-go v0.%d.0", minor))).To(Succeed())
		}
		var minor int

		BeforeEach(func() {
			minor = number(w.must("go.mod", `k8s\.io/client-go v0\.(\d+)\.`))
			for repository, current := range map[string]string{
				"golangci/golangci-lint": tool("GOLANGCI_LINT_VERSION"),
				"helm/helm":              tool("HELM_VERSION"),
				"kubernetes-sigs/kind":   tool("KIND_VERSION"),
				"moby/buildkit":          w.must(toolsFile, `moby/buildkit:(\S+)@`),
			} {
				w.bodies["/api/repos/"+repository+"/releases"] = releasesJSON(githubRelease{Tag: current, PublishedAt: old})
			}
			w.bodies["/proxy/golang.org/x/vuln/@v/list"] = tool("GOVULNCHECK_VERSION")
			w.bodies["/raw/kubernetes-sigs/controller-tools/HEAD/envtest-releases.yaml"] = fmt.Sprintf("releases: {v%s: {}, v1.%d.0: {}}", tool("ENVTEST_K8S_VERSION"), minor+1)
			// Not from go.mod, because an update of Gardener can raise that one first.
			w.bodies["/k8s/release/stable-1."+w.must(toolsFile, `kindest/node:v1\.(\d+)\.`)+".txt"] = tool("KUBECTL_VERSION") + "\n"
		})

		It("does nothing if all of them are new", func(ctx SpecContext) {
			result, files := w.compute(ctx, "tools")
			Expect(result).To(BeZero())
			Expect(files).To(BeEmpty())
		})

		It("has a readable title for a name with several words", func(ctx SpecContext) {
			w.bodies["/raw/kubernetes-sigs/controller-tools/HEAD/envtest-releases.yaml"] = fmt.Sprintf("releases: {v1.%d.99: {}}", minor)
			result, _ := w.compute(ctx, "tools")
			Expect(result.Title).To(Equal(fmt.Sprintf("chore: update Kubernetes in the integration tests to 1.%d.99", minor)))
		})

		It("takes one and names it", func(ctx SpecContext) {
			current := tool("HELM_VERSION")
			w.bodies["/api/repos/helm/helm/releases"] = releasesJSON(
				githubRelease{Tag: "v3.99.0", PublishedAt: old}, githubRelease{Tag: bump(current, 1), PublishedAt: old})
			before, err := w.read(toolsFile)
			Expect(err).NotTo(HaveOccurred())

			result, files := w.compute(ctx, "tools")
			Expect(result.Versions).To(Equal("Helm " + bump(current, 1)))
			Expect(result.Title).To(Equal("chore: update Helm to " + bump(current, 1)))
			Expect(files).To(Equal(map[string]string{
				toolsFile: strings.Replace(before, "HELM_VERSION="+current, "HELM_VERSION="+bump(current, 1), 1),
			}))
		})

		It("takes all of them with their digests", func(ctx SpecContext) {
			lint, vuln, helm := bump(tool("GOLANGCI_LINT_VERSION"), 1), bump(tool("GOVULNCHECK_VERSION"), 1), bump(tool("HELM_VERSION"), 1)
			kind, envtest, kubectl := bump(tool("KIND_VERSION"), 1), fmt.Sprintf("1.%d.99", minor), fmt.Sprintf("v1.%d.99", minor-1)
			buildkit := bump(w.must(toolsFile, `moby/buildkit:(\S+)@`), 1)
			image := func(minor int) string {
				return fmt.Sprintf("kindest/node:v1.%d.98@sha256:%s", minor, digestOf(fmt.Sprint(minor)))
			}

			w.bodies["/api/repos/golangci/golangci-lint/releases"] = releasesJSON(githubRelease{Tag: lint, PublishedAt: old})
			w.bodies["/proxy/golang.org/x/vuln/@v/list"] = vuln
			w.bodies["/proxy/golang.org/x/vuln/@v/"+vuln+".info"] = `{"Time": "2030-01-01T00:00:00Z"}`
			w.bodies["/api/repos/helm/helm/releases"] = releasesJSON(githubRelease{Tag: helm, PublishedAt: old})
			w.bodies["/api/repos/moby/buildkit/releases"] = releasesJSON(githubRelease{Tag: buildkit, PublishedAt: old})
			w.bodies["/docker/v2/moby/buildkit/manifests/"+buildkit] = "manifest"
			w.bodies["/raw/kubernetes-sigs/controller-tools/HEAD/envtest-releases.yaml"] = fmt.Sprintf("releases: {v%s: {}, v1.%d.0: {}}", envtest, minor+1)
			w.bodies["/api/repos/kubernetes-sigs/kind/releases"] = releasesJSON(githubRelease{
				Tag: kind, PublishedAt: old, Body: "`" + image(minor) + "`\n`" + image(minor-1) + "`\n`" + image(minor-2) + "`",
			})
			w.bodies["/github/kubernetes-sigs/kind/releases/download/"+kind+"/kind-linux-amd64.sha256sum"] = digestOf("kind") + "  kind-linux-amd64\n"
			w.bodies[fmt.Sprintf("/k8s/release/stable-1.%d.txt", minor-1)] = kubectl
			w.bodies["/k8s/release/"+kubectl+"/bin/linux/amd64/kubectl.sha256"] = digestOf("kubectl")

			result, files := w.compute(ctx, "tools")
			Expect(result.Title).To(Equal("chore: update 8 tools"))
			Expect(strings.Count(result.Body, "| [")).To(Equal(8))
			values := regexp.MustCompile(`(?m)^[A-Z].*$`).FindAllString(files[toolsFile], -1)
			Expect(values).To(ConsistOf(
				"GOLANGCI_LINT_VERSION="+lint,
				"GOVULNCHECK_VERSION="+vuln,
				"HELM_VERSION="+helm,
				"BUILDKIT_IMAGE=moby/buildkit:"+buildkit+"@sha256:"+digestOf("manifest"),
				"ENVTEST_K8S_VERSION="+envtest,
				"KIND_VERSION="+kind,
				"KIND_SHA256="+digestOf("kind"),
				"KIND_NODE_IMAGE="+image(minor-1),
				"KUBECTL_VERSION="+kubectl,
				"KUBECTL_SHA256="+digestOf("kubectl"),
			))
		})

		It("takes the node image of a new kind, even if it has the same version of Kubernetes", func(ctx SpecContext) {
			current, image := tool("KIND_VERSION"), tool("KIND_NODE_IMAGE")
			name, digest, _ := strings.Cut(image, "@")
			rebuilt := name + "@sha256:" + digestOf("rebuilt")
			w.bodies["/api/repos/kubernetes-sigs/kind/releases"] = releasesJSON(githubRelease{Tag: current, PublishedAt: old, Body: rebuilt})
			result, _ := w.compute(ctx, "tools")
			Expect(result).To(BeZero(), "somebody has only changed the notes")
			Expect(tool("KIND_NODE_IMAGE")).To(Equal(image))

			next := bump(current, 1)
			useClientGo(number(w.must(toolsFile, `kindest/node:v1\.(\d+)\.`)) + 1)
			w.bodies["/api/repos/kubernetes-sigs/kind/releases"] = releasesJSON(githubRelease{Tag: next, PublishedAt: old, Body: rebuilt})
			w.bodies["/github/kubernetes-sigs/kind/releases/download/"+next+"/kind-linux-amd64.sha256sum"] = digestOf("kind")
			Expect(compute(ctx, w.checkout, "tools", "", GinkgoWriter)).To(Succeed())
			Expect(tool("KIND_VERSION")).To(Equal(next))
			Expect(tool("KIND_NODE_IMAGE")).To(And(Equal(rebuilt), Not(ContainSubstring(digest))))
		})

		It("keeps the nodes while there is no image for the next version of Kubernetes", func(ctx SpecContext) {
			useClientGo(minor + 1)
			w.bodies["/raw/kubernetes-sigs/controller-tools/HEAD/envtest-releases.yaml"] = "releases: {v" + tool("ENVTEST_K8S_VERSION") + ": {}}"
			result, _ := w.compute(ctx, "tools")
			Expect(result.Versions).To(BeEmpty())
		})

		It("reports a new major version and stays on the old one", func(ctx SpecContext) {
			major := bump(tool("HELM_VERSION"), 0)
			w.bodies["/api/repos/helm/helm/releases"] = releasesJSON(githubRelease{Tag: major, PublishedAt: old})
			result, files := w.compute(ctx, "tools")
			Expect(result.Versions).To(BeEmpty())
			Expect(result.Notes).To(ConsistOf(ContainSubstring("Helm " + major)))
			Expect(files).To(BeEmpty())
		})

		It("takes none if one source is broken", func(ctx SpecContext) {
			w.bodies["/api/repos/helm/helm/releases"] = releasesJSON(githubRelease{Tag: bump(tool("HELM_VERSION"), 1), PublishedAt: old})
			delete(w.bodies, "/api/repos/moby/buildkit/releases")
			out := GinkgoT().TempDir()
			Expect(compute(ctx, w.checkout, "tools", out, GinkgoWriter)).To(MatchError(ContainSubstring("moby/buildkit")))
			Expect(filepath.Glob(filepath.Join(out, filesDir, "*"))).To(BeEmpty())
		})
	})
})

// tgz returns an archive with these files.
func tgz(files map[string]string) string {
	GinkgoHelper()
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(compressed)
	for name, content := range files {
		Expect(archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))})).To(Succeed())
		_, err := archive.Write([]byte(content))
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(archive.Close()).To(Succeed())
	Expect(compressed.Close()).To(Succeed())
	return buffer.String()
}
