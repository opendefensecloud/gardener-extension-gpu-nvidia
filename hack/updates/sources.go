// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

// sources are the base URLs that the data comes from.
type sources struct {
	dockerAuth, dockerRegistry string
	github, githubAPI          string
	githubRaw                  string
	goDownloads                string
	goProxy                    string
	kubernetes                 string
	nvidiaCharts               string
	nvidiaDocs                 string
}

var upstream = sources{
	dockerAuth:     "https://auth.docker.io",
	dockerRegistry: "https://registry-1.docker.io",
	github:         "https://github.com",
	githubAPI:      "https://api.github.com",
	githubRaw:      "https://raw.githubusercontent.com",
	goDownloads:    "https://go.dev",
	goProxy:        "https://proxy.golang.org",
	kubernetes:     "https://dl.k8s.io",
	nvidiaCharts:   "https://helm.ngc.nvidia.com/nvidia",
	nvidiaDocs:     "https://docs.nvidia.com",
}

type githubRelease struct {
	Tag         string    `json:"tag_name"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
}

// githubReleases returns the latest 100 releases of a repo, without drafts and pre-releases.
func (c checkout) githubReleases(ctx context.Context, repository string) ([]githubRelease, error) {
	header := http.Header{"Accept": {"application/vnd.github+json"}}
	if c.token != "" {
		header.Set("Authorization", "Bearer "+c.token)
	}
	content, err := fetch.Get(ctx, fmt.Sprintf("%s/repos/%s/releases?per_page=100", c.from.githubAPI, repository), header)
	if err != nil {
		return nil, err
	}
	var all, final []githubRelease
	if err := json.Unmarshal(content, &all); err != nil {
		return nil, fmt.Errorf("can't read the releases of %s: %w", repository, err)
	}
	for _, r := range all {
		if !r.Draft && !r.Prerelease {
			final = append(final, r)
		}
	}
	return final, nil
}

func releasesOf(list []githubRelease) []release {
	var releases []release
	for _, r := range list {
		releases = append(releases, release{r.Tag, r.PublishedAt})
	}
	return releases
}

// moduleReleases returns the final versions of a Go module that are newer than the current one.
func (c checkout) moduleReleases(ctx context.Context, module, current string) ([]release, error) {
	currentVersion, ok := parseVersion(current)
	if !ok {
		return nil, fmt.Errorf("%s: %q isn't a final version", module, current)
	}
	list, err := fetch.Get(ctx, fmt.Sprintf("%s/%s/@v/list", c.from.goProxy, module), nil)
	if err != nil {
		return nil, err
	}
	var releases []release
	for name := range strings.FieldsSeq(string(list)) {
		if v, ok := parseVersion(name); !ok || v.compare(currentVersion) <= 0 {
			continue
		}
		content, err := fetch.Get(ctx, fmt.Sprintf("%s/%s/@v/%s.info", c.from.goProxy, module, name), nil)
		if err != nil {
			return nil, err
		}
		var info struct{ Time time.Time }
		if err := json.Unmarshal(content, &info); err != nil {
			return nil, fmt.Errorf("can't read the date of %s %s: %w", module, name, err)
		}
		releases = append(releases, release{name, info.Time})
	}
	return releases, nil
}

// dockerDigest returns the digest of an image on Docker Hub, or fetch.ErrNotFound if there is none with this tag.
func (c checkout) dockerDigest(ctx context.Context, name, tag string) (string, error) {
	tokenURL := c.from.dockerAuth + "/token?service=registry.docker.io&scope="
	repository, err := fetch.OpenRepository(ctx, tokenURL, c.from.dockerRegistry, name)
	if err != nil {
		return "", err
	}
	return repository.Digest(ctx, tag)
}

var builderImage = regexp.MustCompile(`golang:(\S+@sha256:[0-9a-f]{64})`)

// useGo puts the image with this version of Go into the Dockerfile. It returns false if there is no such image yet.
func (c checkout) useGo(ctx context.Context, goVersion string) (bool, error) {
	digest, err := c.dockerDigest(ctx, "library/golang", goVersion)
	if errors.Is(err, fetch.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	current, err := c.find("Dockerfile", builderImage)
	if err != nil {
		return false, err
	}
	return true, c.replace("Dockerfile", "golang:"+current, fmt.Sprintf("golang:%s@%s", goVersion, digest))
}
