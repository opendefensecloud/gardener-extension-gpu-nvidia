// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Package osversions knows the Garden Linux versions that have a driver image.
//
// The list is in versions.yaml. To change it, set the installer or driver there and run "go run ./hack/osversions".
package osversions

import (
	_ "embed"
	"fmt"
	"slices"
	"sync"

	utilversion "k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/yaml"
)

//go:embed versions.yaml
var embedded []byte

// list returns the embedded list. The unit tests ensure that it can be parsed. It isn't parsed at the start, because the
// generator imports this package and has to report a typo in the file.
var list = sync.OnceValue(func() List {
	l, err := Parse(embedded)
	if err != nil {
		panic(err)
	}
	return l
})

// List is the content of versions.yaml.
type List struct {
	// Installer is the release of the Garden Linux NVIDIA installer that the driver images belong to.
	Installer string `json:"installer"`
	// Driver is the branch of the NVIDIA driver.
	Driver string `json:"driver"`
	// Versions are the Garden Linux versions with a driver image, newest first.
	Versions []Version `json:"versions"`
}

// Version is a Garden Linux version with a driver image.
type Version struct {
	// OS is the version of Garden Linux.
	OS string `json:"os"`
	// Kernel is the version of its kernel. The driver image must match it exactly.
	Kernel string `json:"kernel"`
	// Digest is the digest of the driver image when this list was generated.
	Digest string `json:"digest"`
}

// Parse reads the content of versions.yaml and sorts the versions.
func Parse(data []byte) (List, error) {
	var l List
	if err := yaml.UnmarshalStrict(data, &l); err != nil {
		return List{}, fmt.Errorf("can't read the list of OS versions: %w", err)
	}
	for _, v := range l.Versions {
		if _, err := utilversion.ParseGeneric(v.OS); err != nil {
			return List{}, fmt.Errorf("can't read the list of OS versions: %w", err)
		}
	}
	slices.SortFunc(l.Versions, func(a, b Version) int {
		return slices.Compare(components(b), components(a))
	})
	return l, nil
}

// components returns the numbers of a Garden Linux version. Parse has checked that it is one.
func components(v Version) []uint {
	return utilversion.MustParseGeneric(v.OS).Components()
}

// Installer returns the release of the Garden Linux NVIDIA installer.
func Installer() string {
	return list().Installer
}

// Driver returns the branch of the NVIDIA driver.
func Driver() string {
	return list().Driver
}

// Supported returns the Garden Linux versions that have a driver image, newest first.
func Supported() []string {
	versions := make([]string, 0, len(list().Versions))
	for _, v := range list().Versions {
		versions = append(versions, v.OS)
	}
	return versions
}

// Listed says whether a Garden Linux version has a driver image.
func Listed(version string) bool {
	return slices.ContainsFunc(list().Versions, func(v Version) bool { return v.OS == version })
}
