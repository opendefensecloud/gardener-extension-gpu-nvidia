// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

// toolsFile has the versions of the tools as lines like NAME=value.
const toolsFile = "hack/tools.env"

var (
	clientGoVersion = regexp.MustCompile(`(?m)^\tk8s\.io/client-go v0\.(\d+)\.\d+$`)
	nodeImage       = regexp.MustCompile(`kindest/node:(v1\.(\d+)\.\d+)@sha256:[0-9a-f]{64}`)
)

// tools are the values in toolsFile while they are updated.
type tools struct {
	checkout
	rows, names, notes []string
}

// findTools updates the tools. If one source fails, it updates none. Otherwise, a pull request that somebody has closed
// would come back with fewer tools.
func findTools(ctx context.Context, c checkout) (update, error) {
	t := &tools{checkout: c}
	kubernetes, err := c.find("go.mod", clientGoVersion)
	if err != nil {
		return update{}, err
	}
	if err := errors.Join(
		t.updateRelease(ctx, "golangci-lint", "GOLANGCI_LINT_VERSION", "golangci/golangci-lint"),
		t.updateGovulncheck(ctx),
		t.updateRelease(ctx, "Helm", "HELM_VERSION", "helm/helm"),
		t.updateBuildKit(ctx),
		t.updateEnvtest(ctx, number(kubernetes)),
		t.updateKind(ctx, number(kubernetes)),
	); err != nil {
		return update{}, err
	}
	if len(t.names) == 0 {
		return update{Notes: t.notes}, nil
	}

	title := fmt.Sprintf("chore: update %d tools", len(t.names))
	if len(t.names) == 1 {
		space := strings.LastIndex(t.names[0], " ") // The name of a tool can have more.
		title = "chore: update " + t.names[0][:space] + " to" + t.names[0][space:]
	}
	return update{
		Versions: strings.Join(t.names, ", "),
		Title:    title,
		Body: "This updates the tools that CI and the release use.\n\n| Tool | Before | Now |\n|---|---|---|\n" + strings.Join(t.rows, "\n") +
			"\n\nCI runs all of them, except for BuildKit, which builds the released image. Publish a pre-release if you want to try that first.\n",
		Notes: t.notes,
	}, nil
}

func (t *tools) get(variable string) (string, error) {
	return t.find(toolsFile, regexp.MustCompile(`(?m)^`+variable+`=(\S+)$`))
}

func (t *tools) set(variable, value string) error {
	current, err := t.get(variable)
	if err != nil {
		return err
	}
	return t.replace(toolsFile, variable+"="+current+"\n", variable+"="+value+"\n")
}

// changed adds a tool to the text of the pull request.
func (t *tools) changed(name, before, now, url string) {
	t.rows = append(t.rows, fmt.Sprintf("| [%s](%s) | %s | %s |", name, url, before, now))
	t.names = append(t.names, name+" "+now)
}

// newestRelease returns the newest release with the same major version. It makes a note if there is a newer major version.
func (t *tools) newestRelease(name, current, url string, releases []release) (string, error) {
	currentVersion, ok := parseVersion(current)
	if !ok {
		return "", fmt.Errorf("%s: %q isn't a final version", name, current)
	}
	newest, err := t.newest(current, releases, func(v version) bool { return v[0] == currentVersion[0] })
	if err != nil {
		return "", err
	}
	newestMajor, err := t.newest(current, releases, func(v version) bool { return v[0] > currentVersion[0] })
	if err != nil {
		return "", err
	}
	if newestMajor != current {
		t.notes = append(t.notes, fmt.Sprintf("[%s %s](%s) is a new major version. The daily update stays on %d. Decide when to switch. For that, change `%s`.",
			name, newestMajor, url, currentVersion[0], toolsFile))
	}
	return newest, nil
}

// updateRelease updates a tool that has releases on GitHub.
func (t *tools) updateRelease(ctx context.Context, name, variable, repository string) error {
	current, err := t.get(variable)
	if err != nil {
		return err
	}
	releases, err := t.githubReleases(ctx, repository)
	if err != nil {
		return err
	}
	url := "https://github.com/" + repository + "/releases"
	newest, err := t.newestRelease(name, current, url, releasesOf(releases))
	if err != nil || newest == current {
		return err
	}
	t.changed(name, current, newest, url)
	return t.set(variable, newest)
}

func (t *tools) updateGovulncheck(ctx context.Context) error {
	current, err := t.get("GOVULNCHECK_VERSION")
	if err != nil {
		return err
	}
	releases, err := t.moduleReleases(ctx, "golang.org/x/vuln", current)
	if err != nil {
		return err
	}
	newest, err := t.newestRelease("govulncheck", current, "https://pkg.go.dev/golang.org/x/vuln", releases)
	if err != nil || newest == current {
		return err
	}
	t.changed("govulncheck", current, newest, "https://pkg.go.dev/golang.org/x/vuln")
	return t.set("GOVULNCHECK_VERSION", newest)
}

func (t *tools) updateBuildKit(ctx context.Context) error {
	image, err := t.get("BUILDKIT_IMAGE")
	if err != nil {
		return err
	}
	current, _, _ := strings.Cut(strings.TrimPrefix(image, "moby/buildkit:"), "@")
	releases, err := t.githubReleases(ctx, "moby/buildkit")
	if err != nil {
		return err
	}
	newest, err := t.newestRelease("BuildKit", current, "https://github.com/moby/buildkit/releases", releasesOf(releases))
	if err != nil || newest == current {
		return err
	}
	digest, err := t.dockerDigest(ctx, "moby/buildkit", newest)
	if err != nil {
		return err
	}
	t.changed("BuildKit", current, newest, "https://github.com/moby/buildkit/releases")
	return t.set("BUILDKIT_IMAGE", fmt.Sprintf("moby/buildkit:%s@%s", newest, digest))
}

// updateEnvtest updates the API server of the integration tests. It has the minor version of our Kubernetes client.
func (t *tools) updateEnvtest(ctx context.Context, minor int) error {
	current, err := t.get("ENVTEST_K8S_VERSION")
	if err != nil {
		return err
	}
	content, err := fetch.Get(ctx, t.from.githubRaw+"/kubernetes-sigs/controller-tools/HEAD/envtest-releases.yaml", nil)
	if err != nil {
		return err
	}
	var index struct {
		Releases map[string]any `json:"releases"`
	}
	if err := yaml.Unmarshal(content, &index); err != nil {
		return fmt.Errorf("can't read the list of test API servers: %w", err)
	}
	var releases []release
	for name := range index.Releases {
		releases = append(releases, release{version: strings.TrimPrefix(name, "v")})
	}
	newest, err := t.newest(current, releases, func(v version) bool { return v[0] == 1 && v[1] == minor })
	if err != nil || newest == current {
		return err
	}
	t.changed("Kubernetes in the integration tests", current, newest, "https://github.com/kubernetes-sigs/controller-tools/blob/HEAD/envtest-releases.yaml")
	return t.set("ENVTEST_K8S_VERSION", newest)
}

// updateKind updates kind, the image of its nodes and kubectl. The nodes are one minor version behind our Kubernetes
// client, so that the tests cover two versions.
func (t *tools) updateKind(ctx context.Context, minor int) error {
	const url = "https://github.com/kubernetes-sigs/kind/releases"
	current, err := t.get("KIND_VERSION")
	if err != nil {
		return err
	}
	releases, err := t.githubReleases(ctx, "kubernetes-sigs/kind")
	if err != nil {
		return err
	}
	newest, err := t.newestRelease("kind", current, url, releasesOf(releases))
	if err != nil {
		return err
	}
	if newest != current {
		checksum, err := t.checksum(ctx, fmt.Sprintf("%s/kubernetes-sigs/kind/releases/download/%s/kind-linux-amd64.sha256sum", t.from.github, newest))
		if err != nil {
			return err
		}
		t.changed("kind", current, newest, url)
		if err := errors.Join(t.set("KIND_VERSION", newest), t.set("KIND_SHA256", checksum)); err != nil {
			return err
		}
	}

	currentImage, err := t.get("KIND_NODE_IMAGE")
	if err != nil {
		return err
	}
	currentNode := nodeImage.FindStringSubmatch(currentImage)
	if currentNode == nil {
		return fmt.Errorf("%s has the node image %q", toolsFile, currentImage)
	}
	// The release notes of kind are the only place that says which images fit.
	i := slices.IndexFunc(releases, func(r githubRelease) bool { return r.Tag == newest })
	if i < 0 {
		return fmt.Errorf("GitHub doesn't list the release %s of kind", newest)
	}
	node := currentNode
	for _, match := range nodeImage.FindAllStringSubmatch(releases[i].Body, -1) {
		if number(match[2]) == minor-1 {
			node = match
			break
		}
	}
	if node[1] != currentNode[1] {
		t.changed("Kubernetes in the tests on kind", currentNode[1], node[1], url)
	}
	// Each release of kind has its own images, even for the same version of Kubernetes. But somebody can also edit the
	// release notes later. So without a new release, another digest alone isn't an update.
	if newest != current || node[1] != currentNode[1] {
		if err := t.set("KIND_NODE_IMAGE", node[0]); err != nil {
			return err
		}
	}
	return t.updateKubectl(ctx, node[2])
}

func (t *tools) updateKubectl(ctx context.Context, minor string) error {
	current, err := t.get("KUBECTL_VERSION")
	if err != nil {
		return err
	}
	content, err := fetch.Get(ctx, fmt.Sprintf("%s/release/stable-1.%s.txt", t.from.kubernetes, minor), nil)
	if err != nil {
		return err
	}
	newest, err := t.newest(current, []release{{version: strings.TrimSpace(string(content))}}, nil)
	if err != nil || newest == current {
		return err
	}
	checksum, err := t.checksum(ctx, fmt.Sprintf("%s/release/%s/bin/linux/amd64/kubectl.sha256", t.from.kubernetes, newest))
	if err != nil {
		return err
	}
	t.changed("kubectl", current, newest, "https://kubernetes.io/releases/")
	return errors.Join(t.set("KUBECTL_VERSION", newest), t.set("KUBECTL_SHA256", checksum))
}

// checksum reads the SHA-256 digest at the start of a file.
func (t *tools) checksum(ctx context.Context, url string) (string, error) {
	content, err := fetch.Get(ctx, url, nil)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(content))
	if len(fields) == 0 || !sha256Format.MatchString(fields[0]) {
		return "", fmt.Errorf("%s has no SHA-256 digest", url)
	}
	return fields[0], nil
}
