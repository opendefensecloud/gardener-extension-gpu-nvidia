// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// kinds are the updates. Each has its own branch and pull request.
var kinds = map[string]kind{
	"driver": {findDriver, []string{
		"NOTICE.md", "README.md", "example/shoot.yaml", "pkg/gpuoperator/render_test.go", goldenFile, "pkg/osversions/osversions_test.go", osVersionsFile,
	}},
	"gardener":     {findGardener, []string{"Dockerfile", "README.md", gardenletFile, "go.mod", "go.sum"}},
	"go":           {findGo, []string{"Dockerfile", "go.mod"}},
	"gpu-operator": {findGPUOperator, []string{"NOTICE.md", archivePattern, "pkg/gpuoperator/render.go", "pkg/gpuoperator/render_test.go", goldenFile}},
	"tools":        {findTools, []string{toolsFile}},
}

type kind struct {
	// find changes the files of the checkout if there is something newer.
	find func(context.Context, checkout) (update, error)
	// files are patterns for the only files that the pull request may change.
	files []string
}

// mayChange tells whether the pull request may change a file.
func (k kind) mayChange(file string) bool {
	return slices.ContainsFunc(k.files, func(pattern string) bool {
		match, _ := path.Match(pattern, file)
		return match
	})
}

// update is the result of one check.
type update struct {
	// Versions names what is new, for example "Helm v4.3.4". It is empty if there is nothing to update. Whoever closes the
	// pull request turns down exactly this.
	Versions string `json:"versions,omitempty"`
	// Waiting means that there is something newer that can't be used now. Then, an open pull request for an older one stays.
	Waiting bool `json:"waiting,omitempty"`
	// Title and Body are the text of the pull request.
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
	// Deleted are the files to delete.
	Deleted []string `json:"deleted,omitempty"`
	// Notes say in Markdown what a person must decide, apart from the pull request.
	Notes []string `json:"notes,omitempty"`
	// Error says why the check failed.
	Error string `json:"error,omitempty"`
}

const (
	// resultFile has the update as JSON, and filesDir the changed files.
	resultFile = "update.json"
	filesDir   = "files"
)

// compute looks for an update and changes the files of the checkout. If outDir isn't empty, it writes the result there,
// even if the check fails.
func compute(ctx context.Context, c checkout, name, outDir string, out io.Writer) error {
	kind, found := kinds[name]
	if !found {
		return fmt.Errorf("there is no update called %q", name)
	}

	result, err := kind.find(ctx, c)
	if err != nil {
		result = update{Error: err.Error()}
	}
	if outDir != "" {
		if err := c.save(ctx, &result, filepath.Join(outDir, filesDir)); err != nil {
			return err
		}
		content, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(outDir, resultFile), content, 0o644); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}

	text := "There is nothing to update.\n"
	if result.Versions != "" {
		text = fmt.Sprintf("%s\n\n%s\n", result.Title, result.Body)
	}
	if len(result.Notes) > 0 {
		text += "\nA person must decide:\n- " + strings.Join(result.Notes, "\n- ") + "\n"
	}
	_, err = io.WriteString(out, text)
	return err
}

// checkout is a checkout of this repo.
type checkout struct {
	dir  string
	from sources
	now  time.Time
	// token is for GitHub's API. Without one, GitHub answers only a few requests per hour.
	token string
	run   func(ctx context.Context, dir, name string, args ...string) (string, error)
}

func (c checkout) read(file string) (string, error) {
	content, err := os.ReadFile(filepath.Join(c.dir, file))
	return string(content), err
}

func (c checkout) write(file, content string) error {
	return os.WriteFile(filepath.Join(c.dir, file), []byte(content), 0o644)
}

// find returns what the first group of the pattern matches in a file.
func (c checkout) find(file string, pattern *regexp.Regexp) (string, error) {
	content, err := c.read(file)
	if err != nil {
		return "", err
	}
	match := pattern.FindStringSubmatch(content)
	if match == nil {
		return "", fmt.Errorf("%s has nothing that matches %s", file, pattern)
	}
	return match[1], nil
}

// replace replaces a text everywhere in a file. If before or after the text a number goes on, it is another version and
// stays. It is an error if the text isn't there, because then the file and this command don't fit together any more.
func (c checkout) replace(file, old, replacement string) error {
	content, err := c.read(file)
	if err != nil {
		return err
	}
	var result strings.Builder
	found := false
	for {
		start := strings.Index(content, old)
		if start < 0 {
			break
		}
		end := start + len(old)
		text := old
		if !numberEnds.MatchString(content[:start]) && !numberStarts.MatchString(content[end:]) {
			text = replacement
			found = true
		}
		result.WriteString(content[:start] + text)
		content = content[end:]
	}
	if !found {
		return fmt.Errorf("%s doesn't contain %q", file, old)
	}
	return c.write(file, result.String()+content)
}

var (
	numberEnds   = regexp.MustCompile(`\d\.?$`)
	numberStarts = regexp.MustCompile(`^\.?\d`)
)

// save copies the files that differ from the last commit to a directory.
func (c checkout) save(ctx context.Context, result *update, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if result.Versions == "" {
		return nil
	}
	list := func(args ...string) ([]string, error) {
		output, err := c.run(ctx, c.dir, "git", append([]string{"ls-files", "-z"}, args...)...)
		files := strings.Split(strings.TrimSuffix(output, "\x00"), "\x00")
		return slices.DeleteFunc(files, func(file string) bool { return file == "" }), err
	}
	deleted, err := list("--deleted")
	if err != nil {
		return err
	}
	changed, err := list("--modified", "--others", "--exclude-standard")
	if err != nil {
		return err
	}

	result.Deleted = deleted
	for _, file := range changed {
		if slices.Contains(deleted, file) {
			continue
		}
		content, err := c.read(file)
		if err != nil {
			return err
		}
		target := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// version is a final version, such as v1.2.3. A pre-release isn't one.
type version [3]int

var versionFormat = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})$`)

func parseVersion(text string) (version, bool) {
	match := versionFormat.FindStringSubmatch(text)
	if match == nil {
		return version{}, false
	}
	var v version
	for i := range v {
		v[i], _ = strconv.Atoi(match[i+1]) // The pattern only allows numbers that fit.
	}
	return v, true
}

func (v version) compare(other version) int {
	return slices.Compare(v[:], other[:])
}

// release is a version that somebody has published. published is zero if the source doesn't say when.
type release struct {
	version   string
	published time.Time
}

// minAge is how old a release must be. A broken one is often replaced within a day.
const minAge = 48 * time.Hour

// newest returns the newest final release, or current if none is newer. fits can rule out versions.
func (c checkout) newest(current string, releases []release, fits func(version) bool) (string, error) {
	newer, err := c.newer(current, releases, fits)
	if err != nil || len(newer) == 0 {
		return current, err
	}
	return newer[0], nil
}

// newer returns all final releases that are newer than current and old enough, the newest one first.
func (c checkout) newer(current string, releases []release, fits func(version) bool) ([]string, error) {
	currentVersion, ok := parseVersion(current)
	if !ok {
		return nil, fmt.Errorf("%q isn't a final version", current)
	}
	candidates := slices.DeleteFunc(slices.Clone(releases), func(r release) bool {
		v, ok := parseVersion(r.version)
		return !ok || v.compare(currentVersion) <= 0 || c.now.Sub(r.published) < minAge || (fits != nil && !fits(v))
	})
	slices.SortFunc(candidates, func(a, b release) int {
		versionA, _ := parseVersion(a.version)
		versionB, _ := parseVersion(b.version)
		return versionB.compare(versionA)
	})
	var versions []string
	for _, candidate := range candidates {
		versions = append(versions, candidate.version)
	}
	return versions, nil
}
