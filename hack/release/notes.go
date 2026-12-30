// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/pkg/osversions"
)

//go:embed notes.md
var notesTemplate string

var (
	digestFormat   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	gardenerModule = regexp.MustCompile(`(?m)^(?:\t|require )github\.com/gardener/gardener (v\S+)`)
)

// notes returns the release notes as Markdown.
func notes(repo string, args []string) (string, error) {
	var data struct {
		Tag, ImageDigest, AMD64Digest, ARM64Digest, ChartDigest string
		Gardener, GPUOperator, Driver, Installer, OSVersions    string
		Exceptions                                              string
	}

	flags := flag.NewFlagSet("notes", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // The error says the same.
	flags.StringVar(&data.Tag, "tag", "", "tag of the release")
	digests := map[string]*string{
		"image-digest": &data.ImageDigest,
		"amd64-digest": &data.AMD64Digest,
		"arm64-digest": &data.ARM64Digest,
		"chart-digest": &data.ChartDigest,
	}
	for name, value := range digests {
		flags.StringVar(value, name, "", "digest of the published artifact")
	}
	if err := flags.Parse(args); err != nil {
		return "", err
	}
	if data.Tag == "" {
		return "", errors.New("--tag has no value")
	}
	for name, value := range digests {
		if !digestFormat.MatchString(*value) {
			return "", fmt.Errorf("--%s isn't a digest: %q", name, *value)
		}
	}

	data.Driver = osversions.Driver()
	data.Installer = osversions.Installer()
	data.OSVersions = strings.Join(osversions.Supported(), ", ")
	var err error
	if data.Gardener, err = gardenerVersion(repo); err != nil {
		return "", err
	}
	if data.GPUOperator, err = gpuOperatorVersion(repo); err != nil {
		return "", err
	}
	// CI has checked the expiry dates before anything was published. An exception that has expired since then must not
	// prevent the release. The zero time is before every date.
	if data.Exceptions, err = listExceptions(repo, time.Time{}); err != nil {
		return "", err
	}

	parsed, err := template.New("notes").Parse(notesTemplate)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	if err := parsed.Execute(&text, data); err != nil {
		return "", err
	}
	return strings.TrimSpace(text.String()), nil
}

// gardenerVersion returns the version of Gardener in go.mod. The tests on kind use the same one.
func gardenerVersion(repo string) (string, error) {
	file := filepath.Join(repo, "go.mod")
	content, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	match := gardenerModule.FindSubmatch(content)
	if match == nil {
		return "", fmt.Errorf("%s has no version of github.com/gardener/gardener", file)
	}
	return string(match[1]), nil
}

// gpuOperatorVersion returns the version of the embedded chart, which is in the name of its archive.
func gpuOperatorVersion(repo string) (string, error) {
	pattern := filepath.Join(repo, "pkg", "gpuoperator", "gpu-operator-*.tgz")
	files, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	if len(files) != 1 {
		return "", fmt.Errorf("found %d files %s instead of one", len(files), pattern)
	}
	return strings.TrimSuffix(strings.TrimPrefix(filepath.Base(files[0]), "gpu-operator-"), ".tgz"), nil
}
