// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
	releases, err := c.moduleReleases(ctx, gardenerModule, current)
	if err != nil {
		return update{}, err
	}
	newest, err := c.newest(current, releases, nil)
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
	if _, err := c.run(ctx, c.dir, "go", "mod", "tidy"); err != nil {
		return update{}, err
	}
	newGo, err := c.find("go.mod", goVersion)
	if err != nil {
		return update{}, err
	}
	if newGo != oldGo {
		found, err := c.useGo(ctx, newGo)
		if err != nil {
			return update{}, err
		}
		if !found {
			return update{}, fmt.Errorf("there is no image golang:%s on Docker Hub, but Gardener %s needs this version", newGo, newest)
		}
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

- [ ] The README still names the right [Kubernetes versions](https://github.com/gardener/gardener/blob/%[2]s/docs/usage/shoot/supported_k8s_versions.md).
- [ ] The release notes of Gardener have no change for extensions that we must follow.
`, current, newest),
	}, nil
}

// findGo updates Go to the newest patch. Another minor version comes with Gardener.
func findGo(ctx context.Context, c checkout) (update, error) {
	current, err := c.find("go.mod", goVersion)
	if err != nil {
		return update{}, err
	}
	currentVersion, ok := parseVersion(current)
	if !ok {
		return update{}, fmt.Errorf("go.mod has the Go version %q", current)
	}

	content, err := fetch.Get(ctx, c.from.goDownloads+"/dl/?mode=json", nil)
	if err != nil {
		return update{}, err
	}
	var downloads []struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(content, &downloads); err != nil {
		return update{}, fmt.Errorf("can't read the list of Go versions: %w", err)
	}
	var releases []release
	supported := false
	sameMinor := func(v version) bool { return v[0] == currentVersion[0] && v[1] == currentVersion[1] }
	for _, download := range downloads {
		name := strings.TrimPrefix(download.Version, "go")
		releases = append(releases, release{version: name})
		if v, ok := parseVersion(name); ok && sameMinor(v) {
			supported = true
		}
	}
	// This list only has the versions that still get fixes.
	if !supported {
		return update{Notes: []string{fmt.Sprintf("Go %d.%d gets no fixes any more. Decide whether to move to a newer one before Gardener does.", currentVersion[0], currentVersion[1])}}, nil
	}
	newest, err := c.newest(current, releases, sameMinor)
	if err != nil || newest == current {
		return update{}, err
	}

	// The image often follows some hours after the release.
	if found, err := c.useGo(ctx, newest); err != nil || !found {
		return update{}, err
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
