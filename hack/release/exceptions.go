// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// expiry matches the start of a reason: the expiry date, followed by an explanation.
var expiry = regexp.MustCompile(`^Expires (\d{4}-\d{2}-\d{2})\.\s+\S`)

// listExceptions returns the findings that grype ignores as a Markdown list. It fails if the file hides others, or if an
// entry isn't allowed.
func listExceptions(repo string, now time.Time) (string, error) {
	file := filepath.Join(repo, ".grype.yaml")
	content, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	// These are all the settings that the file may have. Others, such as "exclude", can hide findings without a reason.
	var config struct {
		OnlyFixed      bool   `json:"only-fixed"`
		FailOnSeverity string `json:"fail-on-severity"`
		ShowSuppressed bool   `json:"show-suppressed"`
		Ignore         []struct {
			Vulnerability string `json:"vulnerability"`
			Package       struct {
				Name string `json:"name"`
			} `json:"package"`
			Reason string `json:"reason"`
		} `json:"ignore"`
	}
	if err := yaml.UnmarshalStrict(content, &config); err != nil {
		return "", fmt.Errorf("can't read %s: %w", file, err)
	}
	if config.OnlyFixed {
		return "", fmt.Errorf("%s: only-fixed hides the findings without a fix", file)
	}
	if len(config.Ignore) == 0 {
		return "There are no exceptions.", nil
	}

	var lines []string
	var problems []error
	for i, entry := range config.Ignore {
		if entry.Vulnerability == "" {
			// It would also hide findings that nobody has looked at.
			problems = append(problems, fmt.Errorf("%s: entry %d names no vulnerability", file, i+1))
			continue
		}
		if err := checkReason(entry.Reason, now); err != nil {
			problems = append(problems, fmt.Errorf("%s: %s: %w", file, entry.Vulnerability, err))
			continue
		}
		line := "- " + entry.Vulnerability
		if entry.Package.Name != "" {
			line += " in " + entry.Package.Name
		}
		// A reason can have several lines, but a list entry is one.
		lines = append(lines, line+": "+strings.Join(strings.Fields(entry.Reason), " "))
	}
	return strings.Join(lines, "\n"), errors.Join(problems...)
}

// checkReason fails if the reason has no expiry date or if that isn't in the future.
func checkReason(reason string, now time.Time) error {
	match := expiry.FindStringSubmatch(reason)
	if match == nil {
		return errors.New(`the reason has to start with "Expires YYYY-MM-DD." and then say why`)
	}
	// This is the start of that day in UTC, so an exception isn't valid on the day itself.
	date, err := time.Parse(time.DateOnly, match[1])
	if err != nil {
		return fmt.Errorf("%s isn't a date", match[1])
	}
	if !date.After(now) {
		return fmt.Errorf("the exception expired on %s", match[1])
	}
	return nil
}
