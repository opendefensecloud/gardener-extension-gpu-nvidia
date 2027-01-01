// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	osVersionsFile      = "pkg/osversions/versions.yaml"
	installerRepository = "gardenlinux/gardenlinux-nvidia-installer"
)

// installerVersions is the file versions.yaml of an installer release.
type installerVersions struct {
	OSVersions []string `json:"os_versions"`
	Drivers    []string `json:"nvidia_drivers"`
}

// findDriver updates the installer release and the list of OS versions. It stays on the same branch of the driver.
func findDriver(ctx context.Context, c checkout) (update, error) {
	before, err := c.osVersions()
	if err != nil {
		return update{}, err
	}
	releases, err := c.githubReleases(ctx, installerRepository)
	if err != nil {
		return update{}, err
	}
	newer, err := c.newer(before.Installer, releasesOf(releases), nil)
	if err != nil {
		return update{}, err
	}
	previous, err := c.installerVersions(ctx, before.Installer)
	if err != nil {
		return update{}, err
	}

	// Not every installer has a driver of every branch. Take the newest one that has ours.
	newest, driver := before.Installer, ""
	latest, latestName := previous, before.Installer
	for i, installer := range newer {
		offered, err := c.installerVersions(ctx, installer)
		if err != nil {
			return update{}, err
		}
		if i == 0 {
			latest, latestName = offered, installer
		}
		if driver = driverOf(before.Driver, offered.Drivers); driver != "" {
			newest = installer
			break
		}
	}
	notes := append(c.newerDriverBranches(ctx, latestName, before.Driver, latest.Drivers), newerGardenLinux(latestName, before.Versions[0].OS, latest.OSVersions)...)
	if latestName != newest {
		notes = append(notes, fmt.Sprintf("[Installer %s](%s) has no driver of branch %s. Some releases have left one out before. If the next one has none either, decide which branch comes next.",
			latestName, installerURL(latestName), before.Driver))
	}
	if newest == before.Installer {
		return update{Notes: notes}, nil
	}

	if err := c.replace(osVersionsFile, fmt.Sprintf("installer: %q", before.Installer), fmt.Sprintf("installer: %q", newest)); err != nil {
		return update{}, err
	}
	output, err := c.run(ctx, c.dir, "go", "run", "./hack/osversions")
	if err != nil {
		return update{}, err
	}
	after, err := c.osVersions()
	if err != nil {
		return update{}, err
	}
	if err := errors.Join(
		c.replace("pkg/osversions/osversions_test.go", fmt.Sprintf("Installer()).To(Equal(%q))", before.Installer), fmt.Sprintf("Installer()).To(Equal(%q))", newest)),
		c.replace("pkg/osversions/osversions_test.go", fmt.Sprintf("%q", before.Versions[0].OS), fmt.Sprintf("%q", after.Versions[0].OS)),
		c.replace("pkg/gpuoperator/render_test.go", "gardenlinux-nvidia-installer/"+before.Installer, "gardenlinux-nvidia-installer/"+newest),
		// Examples that somebody copies must name a version that has a driver.
		c.replace("README.md", before.Versions[0].OS, after.Versions[0].OS),
		c.replace("example/shoot.yaml", before.Versions[0].OS, after.Versions[0].OS),
		c.replace("NOTICE.md", "(https://github.com/"+installerRepository+") "+before.Installer, "(https://github.com/"+installerRepository+") "+newest),
	); err != nil {
		return update{}, err
	}
	warning := c.render(ctx)

	var body strings.Builder
	fmt.Fprintf(&body, "This updates the driver images from installer %s to %s. See the [release notes](%s).\n\n", before.Installer, newest, installerURL(newest))
	fmt.Fprintf(&body, "- **Driver of branch %s:** %s before, %s now\n", before.Driver, driverOf(before.Driver, previous.Drivers), driver)
	fmt.Fprintf(&body, "- **New Garden Linux versions:** %s\n", missingIn(before, after))
	fmt.Fprintf(&body, "- **No longer on the list:** %s\n", missingIn(after, before))
	for line := range strings.Lines(output) {
		if strings.Contains(line, ": left out") {
			fmt.Fprintf(&body, "- %s\n", strings.TrimSpace(line))
		}
	}
	fmt.Fprintf(&body, `
Check before the merge:

- [ ] No GPU worker pool still uses a version that is no longer on the list. New nodes with it would get no driver.
- [ ] If `+"`helm/gpu-operator-values.yaml`"+` has [changed in the installer](https://github.com/%s/compare/%s...%s), the rule for Node Feature Discovery in `+"`pkg/gpuoperator/values.go`"+` still fits.
- [ ] In `+"`%s`"+`, only the repository of the driver has changed.

Nodes that already run keep their driver until somebody replaces them.
%s`, installerRepository, before.Installer, newest, goldenFile, warning)
	return update{
		Versions: "installer " + newest,
		Title:    "feat: update the driver images to installer " + newest,
		Body:     body.String(),
		Notes:    notes,
	}, nil
}

func installerURL(version string) string {
	return fmt.Sprintf("https://github.com/%s/releases/tag/%s", installerRepository, version)
}

func (c checkout) osVersions() (osversions.List, error) {
	content, err := c.read(osVersionsFile)
	if err != nil {
		return osversions.List{}, err
	}
	list, err := osversions.Parse([]byte(content))
	if err == nil && len(list.Versions) == 0 {
		err = fmt.Errorf("%s has no versions", osVersionsFile)
	}
	return list, err
}

func (c checkout) installerVersions(ctx context.Context, version string) (installerVersions, error) {
	content, err := fetch.Get(ctx, fmt.Sprintf("%s/%s/%s/versions.yaml", c.from.githubRaw, installerRepository, version), nil)
	if err != nil {
		return installerVersions{}, err
	}
	var versions installerVersions
	if err := yaml.Unmarshal(content, &versions); err != nil {
		return installerVersions{}, fmt.Errorf("can't read the versions of installer %s: %w", version, err)
	}
	// Some of them end up in the text of a pull request.
	versions.Drivers = slices.DeleteFunc(versions.Drivers, func(driver string) bool {
		_, ok := parseVersion(driver)
		return !ok
	})
	return versions, nil
}

// driverOf returns the driver of a branch, or an empty string if there is none.
func driverOf(branch string, drivers []string) string {
	i := slices.IndexFunc(drivers, func(driver string) bool { return strings.HasPrefix(driver, branch+".") })
	if i < 0 {
		return ""
	}
	return drivers[i]
}

// missingIn returns the OS versions of a list that the other one doesn't have.
func missingIn(other, list osversions.List) string {
	var missing []string
	for _, version := range list.Versions {
		if !slices.ContainsFunc(other.Versions, func(v osversions.Version) bool { return v.OS == version.OS }) {
			missing = append(missing, version.OS)
		}
	}
	if len(missing) == 0 {
		return "none"
	}
	return strings.Join(missing, ", ")
}

// newerDriverBranches says if the installer has a driver of a newer branch with long-term support. Only NVIDIA knows
// which branches have that.
func (c checkout) newerDriverBranches(ctx context.Context, installer, current string, drivers []string) []string {
	var branches map[string]struct {
		Type string `json:"type"`
	}
	content, err := fetch.Get(ctx, c.from.nvidiaDocs+"/datacenter/tesla/drivers/releases.json", nil)
	if err == nil {
		err = json.Unmarshal(content, &branches)
	}
	if err != nil {
		return []string{fmt.Sprintf("NVIDIA's list of driver branches can't be read, so nobody knows whether a newer one has long-term support:\n%s", codeBlock(err.Error()))}
	}

	var notes []string
	for _, driver := range drivers {
		branch, _, _ := strings.Cut(driver, ".")
		if number(branch) > number(current) && branches[branch].Type == "lts branch" {
			notes = append(notes, fmt.Sprintf("[Installer %s](%s) has the driver %s. Its branch %s is newer than %s, and NVIDIA gives it long-term support, too. Decide whether to switch. For that, change `driver` in `%s`, and follow the README for the rest.",
				installer, installerURL(installer), driver, branch, current, osVersionsFile))
		}
	}
	return notes
}

// newerGardenLinux says if the installer has images for a newer major version of Garden Linux than our list.
func newerGardenLinux(installer, current string, osVersions []string) []string {
	major := func(osVersion string) int {
		text, _, _ := strings.Cut(osVersion, ".")
		return number(text)
	}
	newest := 0
	for _, osVersion := range osVersions {
		newest = max(newest, major(osVersion))
	}
	if newest <= major(current) {
		return nil
	}
	return []string{fmt.Sprintf("[Installer %s](%s) supports Garden Linux %d, but our list only has versions of %d. Decide whether to support both. The list comes from `osPrefix` in `hack/osversions/main.go`.",
		installer, installerURL(installer), newest, major(current))}
}

// number returns the number in a text, or 0 if it isn't one.
func number(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return n
}
