// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

const (
	archivePattern = "pkg/gpuoperator/gpu-operator-v*.tgz"
	goldenFile     = "pkg/gpuoperator/testdata/golden.yaml"
)

var (
	archiveName   = regexp.MustCompile(`(?m)^//go:embed gpu-operator-(v\S+)\.tgz$`)
	archiveDigest = regexp.MustCompile(`(?m)^const archiveSHA256 = "([0-9a-f]{64})"$`)
	nfdVersion    = regexp.MustCompile(`node-feature-discovery\) \| (\S+) \|`)
	sha256Format  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// findGPUOperator updates the embedded chart of the GPU Operator.
func findGPUOperator(ctx context.Context, c checkout) (update, error) {
	current, err := c.find("pkg/gpuoperator/render.go", archiveName)
	if err != nil {
		return update{}, err
	}

	content, err := fetch.Get(ctx, c.from.nvidiaCharts+"/index.yaml", nil)
	if err != nil {
		return update{}, err
	}
	var index struct {
		Entries map[string][]struct {
			Version string    `json:"version"`
			Created time.Time `json:"created"`
			Digest  string    `json:"digest"`
		} `json:"entries"`
	}
	if err := yaml.Unmarshal(content, &index); err != nil {
		return update{}, fmt.Errorf("can't read the index of NVIDIA's Helm repository: %w", err)
	}
	var releases []release
	digests := map[string]string{}
	for _, chart := range index.Entries["gpu-operator"] {
		releases = append(releases, release{chart.Version, chart.Created})
		digests[chart.Version] = chart.Digest
	}
	if len(releases) == 0 {
		return update{}, errors.New("NVIDIA's Helm repository has no chart gpu-operator")
	}
	newest, err := c.newest(current, releases, nil)
	if err != nil || newest == current {
		return update{}, err
	}

	digest := digests[newest]
	if !sha256Format.MatchString(digest) {
		return update{}, fmt.Errorf("NVIDIA's Helm repository has no SHA-256 digest for the chart %s: %q", newest, digest)
	}
	archive, err := fetch.Get(ctx, fmt.Sprintf("%s/charts/gpu-operator-%s.tgz", c.from.nvidiaCharts, newest), nil)
	if err != nil {
		return update{}, err
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256(archive)); sum != digest {
		return update{}, fmt.Errorf("the chart %s has the digest %s, but NVIDIA's Helm repository lists %s", newest, sum, digest)
	}
	newNFD, err := subchartVersion(archive, "gpu-operator/charts/node-feature-discovery/Chart.yaml")
	if err != nil {
		return update{}, fmt.Errorf("chart %s: %w", newest, err)
	}

	oldDigest, err := c.find("pkg/gpuoperator/render_test.go", archiveDigest)
	if err != nil {
		return update{}, err
	}
	oldNFD, err := c.find("NOTICE.md", nfdVersion)
	if err != nil {
		return update{}, err
	}
	archiveFile := func(version string) string {
		return filepath.Join("pkg/gpuoperator", "gpu-operator-"+version+".tgz")
	}
	if err := errors.Join(
		c.write(archiveFile(newest), string(archive)),
		os.Remove(filepath.Join(c.dir, archiveFile(current))),
		c.replace("pkg/gpuoperator/render.go", "gpu-operator-"+current+".tgz", "gpu-operator-"+newest+".tgz"),
		c.replace("pkg/gpuoperator/render_test.go", oldDigest, digest),
		c.replace("NOTICE.md", current, newest),
		c.replace("NOTICE.md", oldNFD, newNFD),
	); err != nil {
		return update{}, err
	}

	return update{
		Versions: "GPU Operator " + newest,
		Title:    "feat: update the GPU Operator to " + newest,
		Body: fmt.Sprintf(`This updates NVIDIA's chart from %[1]s to %[2]s. See the [release notes](https://github.com/NVIDIA/gpu-operator/releases/tag/%[2]s). Node Feature Discovery in it: %[3]s before, %[4]s now.

Check before the merge:

- [ ] The difference in `+"`%[5]s`"+` shows what changes in the shoots. Look for new images, rights, settings and CRDs.
- [ ] The operator needs to run on a GPU node of a test landscape once, because no test here has a GPU.

With the release that contains this, the toolkit and the device plugin restart on all GPU nodes when a shoot is reconciled next.
%[6]s`, current, newest, oldNFD, newNFD, goldenFile, c.render(ctx)),
	}, nil
}

// render renders the chart again. It returns a warning for the pull request if the tests fail.
func (c checkout) render(ctx context.Context) string {
	if _, err := c.run(ctx, c.dir, "go", "test", "./pkg/gpuoperator", "-update"); err != nil {
		return "\n> [!WARNING]\n> `go test ./pkg/gpuoperator -update` fails with this version, so the code or its tests must change, too. You can push that to this branch. If `pkg/gpuoperator/testdata/golden.yaml` has no changes here, it is old, because nothing could be rendered.\n"
	}
	return ""
}

// subchartVersion returns the version in a Chart.yaml inside a chart archive.
func subchartVersion(archive []byte, name string) (string, error) {
	compressed, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return "", err
	}
	files := tar.NewReader(compressed)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("the archive has no file %s", name)
		}
		if err != nil {
			return "", err
		}
		if header.Name != name {
			continue
		}
		content, err := io.ReadAll(files)
		if err != nil {
			return "", err
		}
		var chart struct {
			Version string `json:"version"`
		}
		if err := yaml.Unmarshal(content, &chart); err != nil {
			return "", err
		}
		if _, ok := parseVersion(chart.Version); !ok {
			return "", fmt.Errorf("%s has the version %q", name, chart.Version)
		}
		return chart.Version, nil
	}
}
