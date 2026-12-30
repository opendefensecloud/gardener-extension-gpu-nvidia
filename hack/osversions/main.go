// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Command osversions generates pkg/osversions/versions.yaml, the list of Garden Linux versions with a driver image.
// It reads the installer and the driver from the file and replaces the versions.
//
// With --check it changes nothing, and fails if an image on the list is missing or isn't the same any more.
//
// Run it in the root of the repo. It only reads public data, without credentials.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

const (
	listFile = "pkg/osversions/versions.yaml"
	// osPrefix selects the Garden Linux versions to list.
	osPrefix = "2150."
	// installerRepository is the name of the installer both on GitHub and in the registry.
	installerRepository = "gardenlinux/gardenlinux-nvidia-installer"
)

// sources are the base URLs that the data comes from.
type sources struct {
	// installer has the installer's files, by tag.
	installer string
	// packages has the package index of every Garden Linux version.
	packages string
	// registry has the driver images.
	registry string
}

func main() {
	checkOnly := flag.Bool("check", false, "only check that every image on the list exists and has the listed digest")
	flag.Parse()

	from := sources{
		installer: "https://raw.githubusercontent.com",
		packages:  "https://packages.gardenlinux.io",
		registry:  "https://ghcr.io",
	}
	if err := run(context.Background(), from, listFile, *checkOnly, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, from sources, file string, checkOnly bool, out io.Writer) error {
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	list, err := osversions.Parse(content)
	if err != nil {
		return err
	}

	if checkOnly {
		if err := check(ctx, from.registry, list); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "All %d images exist and have the listed digest.\n", len(list.Versions))
		return err
	}

	list.Versions, err = findVersions(ctx, from, list.Installer, list.Driver, out)
	if err != nil {
		return err
	}
	return os.WriteFile(file, render(list), 0o644)
}

// check compares the list with the registry. The error names every entry that has no image or another digest.
func check(ctx context.Context, registryURL string, list osversions.List) error {
	images, err := openRepository(ctx, registryURL, list.Installer)
	if err != nil {
		return err
	}

	var problems []error
	for _, version := range list.Versions {
		tag := imageTag(list.Driver, version.Kernel)
		digest, err := images.digest(ctx, tag)
		switch {
		case errors.Is(err, errNotFound):
			problems = append(problems, fmt.Errorf("%s: the image %s:%s is missing", version.OS, images.name, tag))
		case err != nil:
			// This says nothing about the image, and the other requests would probably fail too.
			return errors.Join(append(problems, fmt.Errorf("%s: can't ask the registry: %w", version.OS, err))...)
		case digest != version.Digest:
			problems = append(problems, fmt.Errorf("%s: the image %s:%s has the digest %s, but the list says %s",
				version.OS, images.name, tag, digest, version.Digest))
		}
	}
	return errors.Join(problems...)
}

// findVersions returns the OS versions of the installer release that have a driver image.
func findVersions(ctx context.Context, from sources, installer, driver string, out io.Writer) ([]osversions.Version, error) {
	candidates, err := installerVersions(ctx, from.installer, installer)
	if err != nil {
		return nil, fmt.Errorf("can't read the OS versions of installer %s: %w", installer, err)
	}
	images, err := openRepository(ctx, from.registry, installer)
	if err != nil {
		return nil, err
	}

	var versions []osversions.Version
	for _, osVersion := range candidates {
		kernel, err := kernelVersion(ctx, from.packages, osVersion)
		if err != nil {
			return nil, fmt.Errorf("%s: can't find the kernel: %w", osVersion, err)
		}
		tag := imageTag(driver, kernel)
		digest, err := images.digest(ctx, tag)
		if errors.Is(err, errNotFound) {
			if _, err := fmt.Fprintf(out, "%s: left out, because there is no image %s:%s\n", osVersion, images.name, tag); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: can't ask the registry: %w", osVersion, err)
		}
		versions = append(versions, osversions.Version{OS: osVersion, Kernel: kernel, Digest: digest})
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("installer %s has no driver image for any version %s*", installer, osPrefix)
	}
	return versions, nil
}

// installerVersions returns the OS versions that an installer release was meant for. Some may have no image.
func installerVersions(ctx context.Context, baseURL, installer string) ([]string, error) {
	content, err := get(ctx, fmt.Sprintf("%s/%s/%s/versions.yaml", baseURL, installerRepository, installer), nil)
	if err != nil {
		return nil, err
	}
	var release struct {
		OSVersions []string `json:"os_versions"`
	}
	if err := yaml.Unmarshal(content, &release); err != nil {
		return nil, err
	}
	var versions []string
	for _, version := range release.OSVersions {
		if strings.HasPrefix(version, osPrefix) {
			versions = append(versions, version)
		}
	}
	return versions, nil
}

var (
	// kernelPackage matches the package that depends on the kernel of the cloud images.
	kernelPackage = regexp.MustCompile(`(?m)^Package: linux-image-cloud-amd64$`)
	// kernelDependency matches the kernel's own package, which is named after the kernel release.
	kernelDependency = regexp.MustCompile(`(?m)^Depends: .*\blinux-image-(\d\S*)-cloud-amd64 `)
)

// kernelVersion returns the version of the kernel in a Garden Linux version, for example 6.18.70.
func kernelVersion(ctx context.Context, baseURL, osVersion string) (string, error) {
	url := fmt.Sprintf("%s/gardenlinux/dists/%s/main/binary-amd64/Packages.gz", baseURL, osVersion)
	compressed, err := get(ctx, url, nil)
	if err != nil {
		return "", err
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return "", fmt.Errorf("%s: %w", url, err)
	}
	index, err := io.ReadAll(reader)
	if err != nil {
		return "", fmt.Errorf("%s: %w", url, err)
	}

	for stanza := range strings.SplitSeq(string(index), "\n\n") {
		if !kernelPackage.MatchString(stanza) {
			continue
		}
		if match := kernelDependency.FindStringSubmatch(stanza); match != nil {
			return match[1], nil
		}
	}
	return "", fmt.Errorf("%s has no package linux-image-cloud-amd64 that depends on a kernel", url)
}

// imageTag returns the tag of the driver image for a kernel. The GPU Operator builds the same one on a node.
func imageTag(driver, kernel string) string {
	return fmt.Sprintf("%s-%s-cloud-amd64-gardenlinux0", driver, kernel)
}

// repository is the image repository with the drivers of one installer release.
type repository struct {
	name, manifestsURL, token string
}

// openRepository gets the token that ghcr.io wants even for public images.
func openRepository(ctx context.Context, baseURL, installer string) (repository, error) {
	name := fmt.Sprintf("%s/%s/driver", installerRepository, installer)
	content, err := get(ctx, fmt.Sprintf("%s/token?scope=repository:%s:pull", baseURL, name), nil)
	if err != nil {
		return repository{}, fmt.Errorf("can't get a token for the repository %s: %w", name, err)
	}
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(content, &answer); err != nil {
		return repository{}, fmt.Errorf("can't get a token for the repository %s: %w", name, err)
	}
	return repository{name: name, manifestsURL: fmt.Sprintf("%s/v2/%s/manifests/", baseURL, name), token: answer.Token}, nil
}

// digest returns the digest of an image, or errNotFound if there is none with this tag.
func (r repository) digest(ctx context.Context, tag string) (string, error) {
	manifest, err := get(ctx, r.manifestsURL+tag, http.Header{
		"Authorization": {"Bearer " + r.token},
		"Accept": {
			"application/vnd.oci.image.index.v1+json",
			"application/vnd.oci.image.manifest.v1+json",
			"application/vnd.docker.distribution.manifest.list.v2+json",
			"application/vnd.docker.distribution.manifest.v2+json",
		},
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sha256:%x", sha256.Sum256(manifest)), nil
}

// render returns the list as the content of versions.yaml.
func render(list osversions.List) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `# SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
# SPDX-License-Identifier: Apache-2.0

# The Garden Linux versions with a driver image, their kernel and the digest of that image.
# installer and driver are set by hand. "go run ./hack/osversions" generates the versions.
installer: %q
driver: %q
versions:
`, list.Installer, list.Driver)
	for _, version := range list.Versions {
		fmt.Fprintf(&b, "- os: %s\n  kernel: %s\n  digest: %s\n", version.OS, version.Kernel, version.Digest)
	}
	return b.Bytes()
}

var (
	// errNotFound means that the server answered and doesn't have what we asked for.
	errNotFound = errors.New("not found")
	// retryDelays are the waiting times before get tries again.
	retryDelays = []time.Duration{time.Second, 3 * time.Second, 9 * time.Second}

	httpClient = &http.Client{Timeout: 30 * time.Second}
)

// get returns the content of a URL. It tries again if the server is overloaded or can't be reached.
func get(ctx context.Context, url string, header http.Header) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		content, retry, err := getOnce(ctx, url, header)
		if !retry || attempt == len(retryDelays) {
			return content, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryDelays[attempt]):
		}
	}
}

// getOnce returns the content of a URL. retry says whether another try could help.
func getOnce(ctx context.Context, url string, header http.Header) (content []byte, retry bool, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	request.Header = header
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = response.Body.Close() }()

	switch response.StatusCode {
	case http.StatusOK:
		content, err = io.ReadAll(response.Body)
		if err != nil {
			return nil, true, fmt.Errorf("%s: the answer broke off: %w", url, err)
		}
		return content, false, nil
	case http.StatusNotFound:
		return nil, false, fmt.Errorf("%s: %w", url, errNotFound)
	default:
		retry = response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError
		return nil, retry, fmt.Errorf("%s answered %s", url, response.Status)
	}
}
