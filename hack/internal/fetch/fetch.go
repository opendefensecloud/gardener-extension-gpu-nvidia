// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package fetch reads public data for the commands below hack.
package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

var (
	// ErrNotFound means that the server answered and doesn't have what we asked for.
	ErrNotFound = errors.New("not found")
	// RetryDelays are the waiting times before Get tries again. Only tests change them.
	RetryDelays = []time.Duration{time.Second, 3 * time.Second, 9 * time.Second}

	httpClient = &http.Client{Timeout: 30 * time.Second}
)

// Get returns the content of a URL. It tries again if the server is overloaded or can't be reached.
func Get(ctx context.Context, url string, header http.Header) ([]byte, error) {
	return Send(ctx, http.MethodGet, url, header, nil)
}

// Send sends a request and returns the answer. It tries again like Get, but not for a POST. If only the answer to that got
// lost, the second one could create the same thing twice.
func Send(ctx context.Context, method, url string, header http.Header, body []byte) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		content, retry, err := sendOnce(ctx, method, url, header, body)
		if !retry || method == http.MethodPost || attempt == len(RetryDelays) {
			return content, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(RetryDelays[attempt]):
		}
	}
}

// sendOnce sends a request. retry says whether another try could help.
func sendOnce(ctx context.Context, method, url string, header http.Header, body []byte) (content []byte, retry bool, err error) {
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	if header != nil {
		request.Header = header
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = response.Body.Close() }()
	content, err = io.ReadAll(response.Body)
	if err != nil {
		return nil, true, fmt.Errorf("%s: the answer broke off: %w", url, err)
	}

	switch {
	case response.StatusCode < http.StatusMultipleChoices:
		return content, false, nil
	case response.StatusCode == http.StatusNotFound:
		return nil, false, fmt.Errorf("%s: %w", url, ErrNotFound)
	default:
		retry = response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError
		return nil, retry, fmt.Errorf("%s answered %s: %.300s", url, response.Status, content)
	}
}

// Repository is a public image repository.
type Repository struct {
	// Name is the name without the registry.
	Name string

	manifestsURL, token string
}

// OpenRepository gets the token that registries want even for public images. The scope is appended to tokenURL, which
// must end with a parameter, such as https://ghcr.io/token?scope=.
func OpenRepository(ctx context.Context, tokenURL, registryURL, name string) (Repository, error) {
	content, err := Get(ctx, fmt.Sprintf("%srepository:%s:pull", tokenURL, name), nil)
	if err != nil {
		return Repository{}, fmt.Errorf("can't get a token for the repository %s: %w", name, err)
	}
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(content, &answer); err != nil {
		return Repository{}, fmt.Errorf("can't get a token for the repository %s: %w", name, err)
	}
	return Repository{Name: name, manifestsURL: fmt.Sprintf("%s/v2/%s/manifests/", registryURL, name), token: answer.Token}, nil
}

// Digest returns the digest of an image, or ErrNotFound if there is none with this tag.
func (r Repository) Digest(ctx context.Context, tag string) (string, error) {
	manifest, err := Get(ctx, r.manifestsURL+tag, http.Header{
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
