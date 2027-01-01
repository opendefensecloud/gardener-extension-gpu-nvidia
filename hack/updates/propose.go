// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

const (
	// bot is the user that GitHub shows for the token of a workflow.
	bot = "github-actions[bot]"
	// webFlow is the committer of everything that GitHub signs.
	webFlow    = "web-flow"
	issueTitle = "Daily update: a person must decide"
)

// proposer writes to the repo on GitHub.
type proposer struct {
	// api is the URL of the repo in GitHub's API.
	api, token string
	// repository is the owner and the name of the repo.
	repository string
	// base is the branch that the pull requests are for, and commit is the one on it that compute has changed.
	base, commit string
	runURL       string
	out          io.Writer
}

// pullRequest is a pull request or an issue.
type pullRequest struct {
	Number      int     `json:"number"`
	State       string  `json:"state"`
	Title       string  `json:"title"`
	Body        string  `json:"body"`
	MergedAt    *string `json:"merged_at"`
	PullRequest any     `json:"pull_request"`
	Head        struct {
		SHA string `json:"sha"`
	} `json:"head"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// proposeAll handles the results of all checks. A problem with one doesn't stop the others.
func (p proposer) proposeAll(ctx context.Context, dir string) error {
	// "Re-run failed jobs" starts with the old commit again. Our commits would then bring back what is merged since.
	current, err := p.head(ctx, p.base)
	if err != nil {
		return err
	}
	if current != p.commit {
		return fmt.Errorf("%s has moved on from %s to %s since this run started, so start a new run instead of this one", p.base, p.commit, current)
	}

	var problems []error
	var decisions []string
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		notes, err := p.proposeOne(ctx, name, filepath.Join(dir, name))
		if err != nil {
			err = fmt.Errorf("%s: %w", name, err)
			problems = append(problems, err)
			notes = append(notes, "This failed:\n"+codeBlock(err.Error()))
		}
		for _, note := range notes {
			decisions = append(decisions, fmt.Sprintf("**%s:** %s", name, note))
		}
	}
	return errors.Join(append(problems, p.report(ctx, decisions))...)
}

// proposeOne handles the result of one check. It returns what a person must decide.
func (p proposer) proposeOne(ctx context.Context, name, dir string) ([]string, error) {
	content, err := os.ReadFile(filepath.Join(dir, resultFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("the check didn't finish")
	}
	if err != nil {
		return nil, err
	}
	var result update
	if err := json.Unmarshal(content, &result); err != nil {
		return nil, err
	}
	if result.Error != "" {
		return nil, errors.New(result.Error)
	}
	files, err := readFiles(filepath.Join(dir, filesDir), kinds[name])
	if err != nil {
		return result.Notes, err
	}
	for _, file := range result.Deleted {
		if !kinds[name].mayChange(file) {
			return result.Notes, fmt.Errorf("the update must not delete %s", file)
		}
		files[file] = nil
	}
	note, err := p.propose(ctx, "bot/"+name, result, files)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	return result.Notes, err
}

// readFiles reads the changed files. It refuses those that the pull request may not change.
func readFiles(dir string, kind kind) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == dir {
			return nil // An artifact has no empty directories.
		}
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !kind.mayChange(filepath.ToSlash(name)) {
			return fmt.Errorf("the update must not change %s", name)
		}
		files[filepath.ToSlash(name)], err = os.ReadFile(path)
		return err
	})
	return files, err
}

// marker is hidden at the end of each pull request and issue. It says what it proposes, and has a hash of the content and
// the commit of the branch. So if only the branch or only the text could be changed, the next run notices.
type marker struct {
	versions, content, commit string
}

var markerFormat = regexp.MustCompile(`\s*<!-- daily-update: ([^|]*) \| (\S*) \| (\S*) -->`)

func (m marker) String() string {
	return fmt.Sprintf("\n\n<!-- daily-update: %s | %s | %s -->", m.versions, m.content, m.commit)
}

// markerOf returns the last marker, because only that one is surely ours.
func markerOf(body string) marker {
	matches := markerFormat.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return marker{}
	}
	last := matches[len(matches)-1]
	return marker{last[1], last[2], last[3]}
}

// hashOf returns a hash of the changed files. A deleted file has no content.
func hashOf(files map[string][]byte) string {
	var list strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&list, "%q %t %x\n", name, files[name] == nil, sha256.Sum256(files[name]))
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(list.String())))
}

// propose makes the pull request of a branch fit the update. It returns a note if a person must help.
//
// Each step leaves a state that the next run can go on with, because the answer to any request can get lost.
func (p proposer) propose(ctx context.Context, branch string, result update, files map[string][]byte) (string, error) {
	owner, _, _ := strings.Cut(p.repository, "/")
	var all []pullRequest
	query := url.Values{"state": {"all"}, "head": {owner + ":" + branch}, "base": {p.base}, "per_page": {"100"}}
	if err := p.call(ctx, http.MethodGet, "/pulls?"+query.Encode(), nil, &all); err != nil {
		return "", err
	}
	// The newest ones come first. Only ours count.
	all = slices.DeleteFunc(all, func(pr pullRequest) bool { return pr.User.Login != bot })
	open := slices.IndexFunc(all, func(pr pullRequest) bool { return pr.State == "open" })

	head, err := p.head(ctx, branch)
	if err != nil {
		return "", err
	}
	ours, err := p.isOurs(ctx, head, all)
	if err != nil {
		return "", err
	}

	if result.Versions == "" {
		switch {
		case head == "" || !ours || result.Waiting:
			return "", nil
		case open < 0: // Somebody has merged or closed the pull request, and the branch is still there.
			return "", p.deleteBranch(ctx, branch)
		default:
			return "", p.withdraw(ctx, branch, all[open])
		}
	}

	content := maps.Clone(files)
	content[""] = []byte(result.Title + "\n" + result.Body)
	next := marker{versions: result.Versions, content: hashOf(content), commit: head}
	if open >= 0 {
		if !ours {
			p.log("%s: somebody else has pushed to it, so it stays as it is", branch)
			return "", nil
		}
		if markerOf(all[open].Body) == next {
			p.log("%s: pull request #%d is up to date", branch, all[open].Number)
			return "", nil
		}
	} else {
		turnedDown := slices.IndexFunc(all, func(pr pullRequest) bool {
			return pr.MergedAt == nil && markerOf(pr.Body).versions == next.versions
		})
		if turnedDown >= 0 {
			p.log("%s: pull request #%d for the same versions was closed", branch, all[turnedDown].Number)
			return "", nil
		}
		if !ours {
			return fmt.Sprintf("The branch `%s` has commits of somebody else and no open pull request for `%s`, so there is none for %s. Delete the branch if nobody needs it.",
				branch, p.base, result.Versions), nil
		}
	}

	// First the branch, then the text with the marker. If the second request fails, the marker names another commit, and the
	// next run does both again.
	next.commit, err = p.commitFiles(ctx, result.Title, files)
	if err != nil {
		return "", err
	}
	if err := p.setHead(ctx, branch, head, next.commit); err != nil {
		return "", err
	}
	text := map[string]any{"title": result.Title, "body": result.Body + footer(p.runURL) + next.String()}
	if open >= 0 {
		p.log("%s: pull request #%d gets %s", branch, all[open].Number, result.Versions)
		return "", p.call(ctx, http.MethodPatch, fmt.Sprintf("/pulls/%d", all[open].Number), text, nil)
	}
	p.log("%s: opening a pull request for %s", branch, result.Versions)
	text["head"], text["base"] = branch, p.base
	return "", p.call(ctx, http.MethodPost, "/pulls", text, nil)
}

// isOurs tells whether the commit of a branch may be replaced. This is so if this command has made it, if it is merged, or
// if there is no branch.
//
// The name of the bot as the author isn't enough, because "git commit --amend" keeps it. GitHub checks the signature for the
// committer, and only GitHub itself can sign as webFlow. On its website, a person is the author.
func (p proposer) isOurs(ctx context.Context, head string, all []pullRequest) (bool, error) {
	if head == "" || slices.ContainsFunc(all, func(pr pullRequest) bool { return pr.MergedAt != nil && pr.Head.SHA == head }) {
		return true, nil
	}
	type user struct {
		Login string `json:"login"`
	}
	var commit struct {
		Author    user `json:"author"`
		Committer user `json:"committer"`
		Commit    struct {
			Verification struct {
				Verified bool `json:"verified"`
			} `json:"verification"`
		} `json:"commit"`
	}
	err := p.call(ctx, http.MethodGet, "/commits/"+head, nil, &commit)
	return commit.Author.Login == bot && commit.Committer.Login == webFlow && commit.Commit.Verification.Verified, err
}

func footer(runURL string) string {
	return fmt.Sprintf(`
---

Opened by the [daily update](%s).

- **CI waits for you:** select "Approve workflows to run" below.
- **To turn this down,** close it. It comes back with the next version.
- **To change something,** push to this branch. From then on, the daily update leaves it alone.`, runURL)
}

// withdraw closes a pull request that isn't needed any more. Without the marker, it doesn't count as turned down.
func (p proposer) withdraw(ctx context.Context, branch string, pr pullRequest) error {
	p.log("%s: closing pull request #%d", branch, pr.Number)
	change := map[string]any{"state": "closed", "body": markerFormat.ReplaceAllString(pr.Body, "")}
	if err := p.call(ctx, http.MethodPatch, fmt.Sprintf("/pulls/%d", pr.Number), change, nil); err != nil {
		return err
	}
	comment := map[string]any{"body": fmt.Sprintf("There is nothing left to update here, so the [daily update](%s) closes this.", p.runURL)}
	return errors.Join(
		p.call(ctx, http.MethodPost, fmt.Sprintf("/issues/%d/comments", pr.Number), comment, nil),
		p.deleteBranch(ctx, branch),
	)
}

type gitObject struct {
	SHA string `json:"sha"`
}

// head returns the commit of a branch, or an empty string if there is no such branch.
func (p proposer) head(ctx context.Context, branch string) (string, error) {
	var ref struct {
		Object gitObject `json:"object"`
	}
	err := p.call(ctx, http.MethodGet, "/git/ref/heads/"+branch, nil, &ref)
	if errors.Is(err, fetch.ErrNotFound) {
		return "", nil
	}
	return ref.Object.SHA, err
}

// setHead moves or creates a branch. current is its commit now, or empty if it doesn't exist.
func (p proposer) setHead(ctx context.Context, branch, current, commit string) error {
	if current == "" {
		return p.call(ctx, http.MethodPost, "/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil)
	}
	return p.call(ctx, http.MethodPatch, "/git/refs/heads/"+branch, map[string]any{"sha": commit, "force": true}, nil)
}

func (p proposer) deleteBranch(ctx context.Context, branch string) error {
	return p.call(ctx, http.MethodDelete, "/git/refs/heads/"+branch, nil, nil)
}

// commitFiles creates a commit on top of the one that compute has changed. GitHub signs it, because it names no author.
func (p proposer) commitFiles(ctx context.Context, message string, files map[string][]byte) (string, error) {
	var parent struct {
		Tree gitObject `json:"tree"`
	}
	if err := p.call(ctx, http.MethodGet, "/git/commits/"+p.commit, nil, &parent); err != nil {
		return "", err
	}
	var entries []map[string]any
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry := map[string]any{"path": name, "mode": "100644", "type": "blob", "sha": nil} // No SHA means to delete it.
		if content := files[name]; content != nil {
			var blob gitObject
			request := map[string]any{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(content)}
			if err := p.call(ctx, http.MethodPost, "/git/blobs", request, &blob); err != nil {
				return "", err
			}
			entry["sha"] = blob.SHA
		}
		entries = append(entries, entry)
	}
	var tree, commit gitObject
	if err := p.call(ctx, http.MethodPost, "/git/trees", map[string]any{"base_tree": parent.Tree.SHA, "tree": entries}, &tree); err != nil {
		return "", err
	}
	request := map[string]any{"message": message, "tree": tree.SHA, "parents": []string{p.commit}}
	err := p.call(ctx, http.MethodPost, "/git/commits", request, &commit)
	return commit.SHA, err
}

// report keeps one issue with everything that a person must decide. It closes the issue when nothing is left.
func (p proposer) report(ctx context.Context, decisions []string) error {
	var all []pullRequest
	query := url.Values{"state": {"all"}, "creator": {bot}, "sort": {"updated"}, "per_page": {"100"}}
	if err := p.call(ctx, http.MethodGet, "/issues?"+query.Encode(), nil, &all); err != nil {
		return err
	}
	// Anybody can open an issue with the same title, so only ours count.
	all = slices.DeleteFunc(all, func(issue pullRequest) bool {
		return issue.User.Login != bot || issue.Title != issueTitle || issue.PullRequest != nil
	})
	open := slices.IndexFunc(all, func(issue pullRequest) bool { return issue.State == "open" })

	if len(decisions) == 0 {
		if open < 0 {
			return nil
		}
		return p.closeIssue(ctx, all[open])
	}

	text := strings.Join(decisions, "\n\n")
	next := marker{versions: "issue", content: hashOf(map[string][]byte{"": []byte(text)})}
	known := func(issue pullRequest) bool { return markerOf(issue.Body) == next }
	turnedDown := slices.ContainsFunc(all, func(issue pullRequest) bool { return issue.State != "open" && known(issue) })
	content := map[string]any{"body": fmt.Sprintf("The [daily update](%s) can't go on alone here:\n\n%s\n\nThis issue closes itself when nothing is left. If you close it, it stays closed until something changes.%s",
		p.runURL, text, next)}
	switch {
	case turnedDown && open < 0:
		p.log("somebody has closed the issue with the same content")
		return nil
	case turnedDown:
		return p.closeIssue(ctx, all[open])
	case open < 0:
		p.log("opening an issue")
		content["title"] = issueTitle
		return p.call(ctx, http.MethodPost, "/issues", content, nil)
	case known(all[open]):
		return nil
	}

	p.log("changing issue #%d", all[open].Number)
	issue := fmt.Sprintf("/issues/%d", all[open].Number)
	// GitHub notifies nobody about a changed text, only about a comment. The comment comes first, because with the new
	// marker, the next run wouldn't write it any more. GitHub's website and the answers of servers have other line breaks.
	before := unixLines(all[open].Body)
	added := slices.DeleteFunc(slices.Clone(decisions), func(decision string) bool { return strings.Contains(before, unixLines(decision)) })
	if len(added) > 0 {
		comment := map[string]any{"body": "This is new:\n\n" + strings.Join(added, "\n\n")}
		if err := p.call(ctx, http.MethodPost, issue+"/comments", comment, nil); err != nil {
			return err
		}
	}
	return p.call(ctx, http.MethodPatch, issue, content, nil)
}

func unixLines(text string) string {
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// closeIssue closes our issue. Without the marker, it doesn't count as closed by a person.
func (p proposer) closeIssue(ctx context.Context, issue pullRequest) error {
	p.log("closing issue #%d", issue.Number)
	change := map[string]any{"state": "closed", "body": markerFormat.ReplaceAllString(issue.Body, "")}
	return p.call(ctx, http.MethodPatch, fmt.Sprintf("/issues/%d", issue.Number), change, nil)
}

// call sends a request to GitHub's API and reads the answer into a value.
func (p proposer) call(ctx context.Context, method, path string, request, answer any) error {
	header := http.Header{
		"Accept":               {"application/vnd.github+json"},
		"Authorization":        {"Bearer " + p.token},
		"X-Github-Api-Version": {"2022-11-28"},
	}
	var body []byte
	if request != nil {
		var err error
		if body, err = json.Marshal(request); err != nil {
			return err
		}
	}
	content, err := fetch.Send(ctx, method, p.api+path, header, body)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(content, answer); err != nil {
		return fmt.Errorf("%s %s: can't read the answer: %w", method, path, err)
	}
	return nil
}

func (p proposer) log(format string, args ...any) {
	_, _ = fmt.Fprintf(p.out, format+"\n", args...)
}

var fence = regexp.MustCompile(`~{3,}`)

// codeBlock returns a text as Markdown that GitHub shows as it is. So a name such as x@v1 doesn't notify a user.
func codeBlock(text string) string {
	return "~~~~\n" + fence.ReplaceAllString(text, "~~") + "\n~~~~"
}
