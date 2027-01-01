// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

const (
	gardenerModule = "github.com/gardener/gardener"
	// gardenletFile is the part of our chart that refuses gardenlets that are too old.
	gardenletFile = "charts/gardener-extension-gpu-nvidia/templates/gardener-version.yaml"
)

var (
	gardenerVersion = regexp.MustCompile(`(?m)^\tgithub\.com/gardener/gardener (v\S+)$`)
	goVersion       = regexp.MustCompile(`(?m)^go (\S+)$`)
)

// findGardener updates Gardener's library with all modules that it needs, and the oldest supported gardenlet.
func findGardener(ctx context.Context, c checkout) (update, error) {
	current, err := c.find("go.mod", gardenerVersion)
	if err != nil {
		return update{}, err
	}
	// The Go module proxy has the date of the commit, which can be days older than the release.
	releases, err := c.githubReleases(ctx, "gardener/gardener")
	if err != nil {
		return update{}, err
	}
	newest, err := c.newest(current, releasesOf(releases), nil)
	if err != nil || newest == current {
		return update{}, err
	}

	oldGo, err := c.find("go.mod", goVersion)
	if err != nil {
		return update{}, err
	}
	if _, err := c.run(ctx, c.dir, "go", "get", gardenerModule+"@"+newest, gardenerModule+"/pkg/apis@"+newest); err != nil {
		return update{}, err
	}
	missing, err := c.tidy(ctx)
	if err != nil {
		return update{}, err
	}
	warning := ""
	if len(missing) > 0 {
		warning = "\n> [!WARNING]\n> Our code doesn't fit this version yet. Change it and push that to this branch. `go mod tidy` says:\n\n" + codeBlock(strings.Join(missing, "\n")) + "\n"
	}
	newGo, err := c.find("go.mod", goVersion)
	if err != nil {
		return update{}, err
	}
	if newGo != oldGo {
		if err := c.useGoFor(ctx, newGo); err != nil {
			return update{}, err
		}
	}
	replaced, err := c.replacedModules(ctx, newest)
	if err != nil {
		return update{}, err
	}
	if err := errors.Join(
		c.replace(gardenletFile, current, newest),
		c.replace("README.md", current, newest),
	); err != nil {
		return update{}, err
	}

	return update{
		Versions: "Gardener " + newest,
		Title:    "feat!: update Gardener to " + newest,
		Body: fmt.Sprintf(`This updates Gardener's library from %[1]s to %[2]s, with all Go modules that it needs. See the [release notes](https://github.com/gardener/gardener/releases/tag/%[2]s).

> [!IMPORTANT]
> **The next release will refuse every gardenlet older than %[2]s.** Gardener's version skew policy demands it. Landscapes must update Gardener first, and until then, they get no new driver images from us either. So release what they need before you merge this.

Check before the merge:

- [ ] The README still names the right [Kubernetes versions](https://github.com/gardener/gardener/blob/%[2]s/docs/usage/shoot-operations/supported_k8s_versions.md).
- [ ] The release notes of Gardener have no change for extensions that we must follow.
%[3]s%[4]s`, current, newest, replaced, warning),
	}, nil
}

// packageProblem is the last line of what Go prints about a package that it can't load. The lines before say who imports it.
var packageProblem = regexp.MustCompile(`(?m)^\t(\S+: .+)$`)

// tidy runs "go mod tidy". If Gardener has moved or removed packages that we import, it does what is possible and returns
// what Go says about them. Every other problem is an error, because modules could then be missing in go.mod.
func (c checkout) tidy(ctx context.Context) ([]string, error) {
	_, err := c.run(ctx, c.dir, "go", "mod", "tidy")
	if err == nil {
		return nil, nil
	}
	// With -e, Go prints the same, but always succeeds.
	output, forcedErr := c.run(ctx, c.dir, "go", "mod", "tidy", "-e")
	if forcedErr != nil {
		return nil, err
	}
	var missing []string
	for _, match := range packageProblem.FindAllStringSubmatch(output, -1) {
		if !strings.Contains(match[1], "but does not contain package") {
			return nil, err
		}
		missing = append(missing, match[1])
	}
	if len(missing) == 0 {
		return nil, err
	}
	slices.Sort(missing)
	return slices.Compact(missing), nil
}

// useGoFor puts the newest patch of a Go version into go.mod and the Dockerfile. Gardener often asks for an older one, which
// can have known vulnerabilities.
func (c checkout) useGoFor(ctx context.Context, needed string) error {
	newest, _, err := c.newestGo(ctx, needed)
	if err != nil {
		return err
	}
	for _, version := range []string{newest, needed} {
		found, err := c.useGo(ctx, version)
		if err != nil {
			return err
		}
		if found {
			return c.replace("go.mod", "go "+needed+"\n", "go "+version+"\n")
		}
	}
	return fmt.Errorf("there is no image golang:%s on Docker Hub", needed)
}

var replacement = regexp.MustCompile(`(?m)^(?:replace )?\s*([\w./~-]+(?: v[\w.+-]+)?) => ([\w./~-]+(?: v[\w.+-]+)?)`)

// replacedModules returns a check for the pull request if this version of Gardener replaces modules. Go follows that only
// when it builds Gardener itself.
func (c checkout) replacedModules(ctx context.Context, version string) (string, error) {
	content, err := fetch.Get(ctx, fmt.Sprintf("%s/%s/@v/%s.mod", c.from.goProxy, gardenerModule, version), nil)
	if err != nil {
		return "", err
	}
	var modules []string
	for _, match := range replacement.FindAllStringSubmatch(string(content), -1) {
		if !strings.HasPrefix(match[2], "./") {
			modules = append(modules, fmt.Sprintf("`%s` with `%s`", match[1], match[2]))
		}
	}
	if len(modules) == 0 {
		return "", nil
	}
	return fmt.Sprintf("- [ ] Gardener replaces %s, which doesn't apply to us. Either we don't need that, or our `go.mod` gets the same line.\n", strings.Join(modules, ", ")), nil
}

// findGo updates Go to the newest patch. Another minor version comes with Gardener.
func findGo(ctx context.Context, c checkout) (update, error) {
	current, err := c.find("go.mod", goVersion)
	if err != nil {
		return update{}, err
	}
	newest, supported, err := c.newestGo(ctx, current)
	if err != nil {
		return update{}, err
	}
	if !supported {
		return update{
			Waiting: true,
			Notes:   []string{fmt.Sprintf("The minor version of Go %s gets no fixes any more. Decide whether to move to a newer one before Gardener does.", current)},
		}, nil
	}
	if newest == current {
		return update{}, nil
	}

	// The image often follows some hours after the release.
	found, err := c.useGo(ctx, newest)
	if err != nil {
		return update{}, err
	}
	if !found {
		return update{Waiting: true}, nil
	}
	if err := c.replace("go.mod", "go "+current+"\n", "go "+newest+"\n"); err != nil {
		return update{}, err
	}
	return update{
		Versions: "Go " + newest,
		Title:    "chore: update Go to " + newest,
		Body: fmt.Sprintf("This updates Go from %s to %s, in `go.mod` and in the image that builds our binary. See the [release history](https://go.dev/doc/devel/release#go%s).\n\n"+
			"If it fixes a vulnerability that affects the extension, publish a release afterwards.\n", current, newest, newest),
	}, nil
}

// newestGo returns the newest patch of a Go version, and whether its minor version still gets fixes.
func (c checkout) newestGo(ctx context.Context, current string) (newest string, supported bool, err error) {
	currentVersion, ok := parseVersion(current)
	if !ok {
		return "", false, fmt.Errorf("go.mod has the Go version %q", current)
	}
	// This list only has the versions that still get fixes.
	content, err := fetch.Get(ctx, c.from.goDownloads+"/dl/?mode=json", nil)
	if err != nil {
		return "", false, err
	}
	var downloads []struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(content, &downloads); err != nil {
		return "", false, fmt.Errorf("can't read the list of Go versions: %w", err)
	}
	var releases []release
	sameMinor := func(v version) bool { return v[0] == currentVersion[0] && v[1] == currentVersion[1] }
	for _, download := range downloads {
		name := strings.TrimPrefix(download.Version, "go")
		releases = append(releases, release{version: name})
		if v, ok := parseVersion(name); ok && sameMinor(v) {
			supported = true
		}
	}
	newest, err = c.newest(current, releases, sameMinor)
	return newest, supported, err
}
