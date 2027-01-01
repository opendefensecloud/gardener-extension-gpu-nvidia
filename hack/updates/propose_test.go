// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/opendefensecloud/gardener-extension-gpu-nvidia/hack/internal/fetch"
)

const (
	baseCommit = "base-commit"
	person     = "somebody"
)

type fakeCommit struct {
	message string
	// author and committer are logins, and verified says whether GitHub trusts the signature of the committer.
	author, committer string
	verified          bool
	parents           []string
	// files are the changes against the first parent. nil means that the file is deleted.
	files map[string]*string
}

// fakeGitHub is the part of GitHub's API that the command uses, for one repo.
type fakeGitHub struct {
	url      string
	branches map[string]string
	commits  map[string]fakeCommit
	blobs    map[string]string
	trees    map[string]map[string]*string
	// items are the pull requests and issues. The one with the number 1 comes first.
	items    []map[string]any
	comments map[int][]string
	// writes are the requests that change something, apart from those for objects that no branch has.
	writes []string
	// fail is a request that the server refuses, and lose is one that it carries out without an answer. Both look like
	// "POST /pulls".
	fail, lose string
}

func newFakeGitHub() *fakeGitHub {
	g := &fakeGitHub{
		branches: map[string]string{"main": baseCommit}, commits: map[string]fakeCommit{baseCommit: {}},
		blobs: map[string]string{}, trees: map[string]map[string]*string{}, comments: map[int][]string{},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer GinkgoRecover()
		g.serve(w, r)
	}))
	DeferCleanup(server.Close)
	g.url = server.URL
	return g
}

var (
	itemPath    = regexp.MustCompile(`^/(pulls|issues)/(\d+)$`)
	commentPath = regexp.MustCompile(`^/issues/(\d+)/comments$`)
)

func (g *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	Expect(r.Header.Get("Authorization")).To(Equal("Bearer secret"))
	path := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo")
	var body map[string]any
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
	}
	request := r.Method + " " + path
	if request == g.fail {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	if request == g.lose {
		defer w.WriteHeader(http.StatusBadGateway)
		w = httptest.NewRecorder()
	}
	if r.Method != http.MethodGet && !slices.Contains([]string{"/git/blobs", "/git/trees", "/git/commits"}, path) {
		g.writes = append(g.writes, request)
	}
	answer := func(value any) { Expect(json.NewEncoder(w).Encode(value)).To(Succeed()) }

	switch {
	case request == "GET /pulls":
		Expect(r.URL.Query().Get("state")).To(Equal("all"))
		answer(g.list(func(item map[string]any) bool {
			return item["head"] != nil && "owner:"+item["head"].(string) == r.URL.Query().Get("head") && item["base"] == r.URL.Query().Get("base")
		}))
	case request == "GET /issues":
		Expect(r.URL.Query().Get("state")).To(Equal("all"))
		answer(g.list(func(map[string]any) bool { return true }))
	case request == "POST /pulls":
		Expect(g.branches).To(HaveKey(body["head"]))
		for _, item := range g.items {
			Expect(item["head"] == body["head"] && item["state"] == "open").To(BeFalse(), "GitHub allows only one open pull request")
		}
		answer(g.add(bot, body))
	case request == "POST /issues":
		answer(g.add(bot, body))
	case commentPath.MatchString(path):
		number, _ := strconv.Atoi(commentPath.FindStringSubmatch(path)[1])
		g.comments[number] = append(g.comments[number], body["body"].(string))
	case itemPath.MatchString(path) && r.Method == http.MethodPatch:
		number, _ := strconv.Atoi(itemPath.FindStringSubmatch(path)[2])
		maps.Copy(g.items[number-1], body)

	case strings.HasPrefix(path, "/git/ref/heads/"):
		commit, found := g.branches[strings.TrimPrefix(path, "/git/ref/heads/")]
		if !found {
			http.NotFound(w, r)
			return
		}
		answer(map[string]any{"object": map[string]any{"sha": commit}})
	case request == "POST /git/refs":
		branch := strings.TrimPrefix(body["ref"].(string), "refs/heads/")
		Expect(g.branches).NotTo(HaveKey(branch))
		g.branches[branch] = body["sha"].(string)
	case strings.HasPrefix(path, "/git/refs/heads/"):
		branch := strings.TrimPrefix(path, "/git/refs/heads/")
		Expect(g.branches).To(HaveKey(branch))
		if r.Method == http.MethodDelete {
			delete(g.branches, branch)
			for _, item := range g.items {
				if item["head"] == branch {
					item["state"] = "closed"
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		Expect(body["force"]).To(BeTrue())
		g.branches[branch] = body["sha"].(string)

	case strings.HasPrefix(path, "/commits/"):
		commit, found := g.commits[strings.TrimPrefix(path, "/commits/")]
		Expect(found).To(BeTrue())
		answer(map[string]any{
			"author":    map[string]any{"login": commit.author},
			"committer": map[string]any{"login": commit.committer},
			"commit":    map[string]any{"verification": map[string]any{"verified": commit.verified}},
		})
	case request == "GET /git/commits/"+baseCommit:
		answer(map[string]any{"tree": map[string]any{"sha": "base-tree"}})
	case request == "POST /git/blobs":
		Expect(body["encoding"]).To(Equal("base64"))
		content, err := base64.StdEncoding.DecodeString(body["content"].(string))
		Expect(err).NotTo(HaveOccurred())
		sha := "blob-" + strconv.Itoa(len(g.blobs))
		g.blobs[sha] = string(content)
		answer(map[string]any{"sha": sha})
	case request == "POST /git/trees":
		Expect(body["base_tree"]).To(Equal("base-tree"))
		files := map[string]*string{}
		for _, entry := range body["tree"].([]any) {
			entry := entry.(map[string]any)
			Expect(entry["mode"]).To(Equal("100644"))
			files[entry["path"].(string)] = nil
			if sha, ok := entry["sha"].(string); ok {
				content := g.blobs[sha]
				files[entry["path"].(string)] = &content
			}
		}
		sha := "tree-" + strconv.Itoa(len(g.trees))
		g.trees[sha] = files
		answer(map[string]any{"sha": sha})
	case request == "POST /git/commits":
		// GitHub only signs commits without these.
		Expect(body).NotTo(Or(HaveKey("author"), HaveKey("committer")))
		sha := "commit-" + strconv.Itoa(len(g.commits))
		g.commits[sha] = fakeCommit{message: body["message"].(string), author: bot, committer: "web-flow", verified: true, parents: []string{body["parents"].([]any)[0].(string)}, files: g.trees[body["tree"].(string)]}
		answer(map[string]any{"sha": sha})
	default:
		Fail("unexpected request " + request)
	}
}

// add adds a pull request or an issue.
func (g *fakeGitHub) add(user string, item map[string]any) map[string]any {
	item = maps.Clone(item)
	item["number"], item["state"], item["user"] = len(g.items)+1, "open", map[string]any{"login": user}
	if item["head"] != nil {
		item["pull_request"] = map[string]any{}
	}
	g.items = append(g.items, item)
	return item
}

// merge marks a pull request as merged. The branch stays.
func (g *fakeGitHub) merge(number int) {
	item := g.items[number-1]
	item["state"], item["merged_at"], item["sha"] = "closed", "2030-01-01T00:00:00Z", g.branches[item["head"].(string)]
}

// list returns the matching items, newest first.
func (g *fakeGitHub) list(match func(map[string]any) bool) []map[string]any {
	list := []map[string]any{}
	for _, item := range slices.Backward(g.items) {
		if match(item) {
			shown := maps.Clone(item)
			if item["head"] != nil {
				shown["head"] = map[string]any{"sha": item["sha"]}
			}
			list = append(list, shown)
		}
	}
	return list
}

var _ = Describe("propose", func() {
	const (
		branch = "bot/go"
		title  = "chore: update Go to 9.9.9"
	)
	var (
		github *fakeGitHub
		p      proposer
		dir    string
	)

	// put saves the result of a check the way compute does.
	put := func(name string, result update, files map[string]string) {
		GinkgoHelper()
		base := filepath.Join(dir, name)
		Expect(os.RemoveAll(base)).To(Succeed())
		Expect(os.MkdirAll(base, 0o755)).To(Succeed())
		content, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(base, resultFile), content, 0o600)).To(Succeed())
		for file, content := range files {
			target := filepath.Join(base, filesDir, file)
			Expect(os.MkdirAll(filepath.Dir(target), 0o755)).To(Succeed())
			Expect(os.WriteFile(target, []byte(content), 0o600)).To(Succeed())
		}
	}
	putGo := func(version string) {
		GinkgoHelper()
		put("go", update{Versions: "Go " + version, Title: "chore: update Go to " + version, Body: "Text about " + version + "\n"},
			map[string]string{"go.mod": "go " + version, "Dockerfile": "FROM golang:" + version})
	}
	// push puts a commit of somebody on the branch.
	push := func(commit fakeCommit) {
		sha := "pushed-" + strconv.Itoa(len(github.commits))
		github.commits[sha] = commit
		github.branches[branch] = sha
	}
	// propose runs the command and returns what it has changed on GitHub.
	propose := func(ctx context.Context) []string {
		GinkgoHelper()
		github.writes = nil
		Expect(p.proposeAll(ctx, dir)).To(Succeed())
		return github.writes
	}

	BeforeEach(func() {
		delays := fetch.RetryDelays
		fetch.RetryDelays = nil
		DeferCleanup(func() { fetch.RetryDelays = delays })

		github = newFakeGitHub()
		p = proposer{api: github.url + "/repos/owner/repo", token: "secret", repository: "owner/repo", base: "main", commit: baseCommit, runURL: "https://run", out: GinkgoWriter}
		dir = GinkgoT().TempDir()
		for name := range kinds {
			put(name, update{}, nil)
		}
	})

	It("does nothing if there is nothing", func(ctx SpecContext) {
		Expect(propose(ctx)).To(BeEmpty())
	})

	It("opens a pull request with one commit on top of the checked one", func(ctx SpecContext) {
		putGo("9.9.9")
		Expect(propose(ctx)).To(Equal([]string{"POST /git/refs", "POST /pulls"}))

		commit := github.commits[github.branches[branch]]
		Expect(commit.message).To(Equal(title))
		Expect(commit.parents).To(Equal([]string{baseCommit}))
		Expect(commit.files).To(HaveLen(2))
		Expect(*commit.files["go.mod"]).To(Equal("go 9.9.9"))
		Expect(github.items).To(HaveLen(1))
		Expect(github.items[0]).To(And(HaveKeyWithValue("title", title), HaveKeyWithValue("head", branch), HaveKeyWithValue("base", "main"),
			HaveKeyWithValue("body", And(HavePrefix("Text about 9.9.9\n"), ContainSubstring("Approve workflows to run")))))
	})

	It("writes nothing if the base has moved on", func(ctx SpecContext) {
		putGo("9.9.9")
		github.branches["main"] = "merged-since"
		Expect(p.proposeAll(ctx, dir)).To(MatchError(ContainSubstring("start a new run")))
		Expect(github.writes).To(BeEmpty())
	})

	DescribeTable("recovers in the next run if an answer gets lost", func(ctx SpecContext, request string) {
		putGo("9.9.9")
		github.lose = request
		Expect(p.proposeAll(ctx, dir)).To(MatchError(ContainSubstring("502")))
		github.lose = ""
		propose(ctx)
		Expect(propose(ctx)).To(BeEmpty())
		Expect(github.list(func(item map[string]any) bool { return item["state"] == "open" })).To(ConsistOf(HaveKeyWithValue("title", title)))
		Expect(*github.commits[github.branches[branch]].files["go.mod"]).To(Equal("go 9.9.9"))
	},
		Entry("for the branch", "POST /git/refs"),
		Entry("for the pull request", "POST /pulls"),
	)

	It("copies files byte by byte, and deletes files", func(ctx SpecContext) {
		put("gpu-operator", update{Versions: "GPU Operator v2.0.0", Title: "x", Deleted: []string{"pkg/gpuoperator/gpu-operator-v1.0.0.tgz"}},
			map[string]string{"pkg/gpuoperator/gpu-operator-v2.0.0.tgz": "\x00\xff\x1f"})
		propose(ctx)
		files := github.commits[github.branches["bot/gpu-operator"]].files
		Expect(files).To(HaveLen(2))
		Expect(*files["pkg/gpuoperator/gpu-operator-v2.0.0.tgz"]).To(Equal("\x00\xff\x1f"))
		Expect(files).To(HaveKeyWithValue("pkg/gpuoperator/gpu-operator-v1.0.0.tgz", BeNil()))
	})

	Describe("with an open pull request", func() {
		BeforeEach(func(ctx SpecContext) {
			putGo("9.9.9")
			propose(ctx)
		})

		It("leaves it alone while nothing changes", func(ctx SpecContext) {
			github.items[0]["title"] = "changed by a person"
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("replaces it with a newer version", func(ctx SpecContext) {
			putGo("9.9.10")
			Expect(propose(ctx)).To(Equal([]string{"PATCH /git/refs/heads/bot/go", "PATCH /pulls/1"}))
			Expect(github.items[0]["title"]).To(Equal("chore: update Go to 9.9.10"))
			Expect(github.commits[github.branches[branch]].parents).To(Equal([]string{baseCommit}))
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("builds it again if main has changed one of its files", func(ctx SpecContext) {
			put("go", update{Versions: "Go 9.9.9", Title: title}, map[string]string{"go.mod": "go 9.9.9\nmore", "Dockerfile": "FROM golang:9.9.9"})
			Expect(propose(ctx)).To(HaveLen(2))
			Expect(*github.commits[github.branches[branch]].files["go.mod"]).To(HaveSuffix("more"))
		})

		It("builds it again if only the text has changed, for example without a warning", func(ctx SpecContext) {
			put("go", update{Versions: "Go 9.9.9", Title: title, Body: "Another text\n"}, map[string]string{"go.mod": "go 9.9.9", "Dockerfile": "FROM golang:9.9.9"})
			propose(ctx)
			Expect(github.items[0]["body"]).To(HavePrefix("Another text\n"))
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("goes back to the older version if the newer one disappears before the text has changed", func(ctx SpecContext) {
			putGo("9.9.10")
			github.fail = "PATCH /pulls/1"
			Expect(p.proposeAll(ctx, dir)).NotTo(Succeed())
			github.fail = ""
			putGo("9.9.9")
			propose(ctx)
			Expect(github.items[0]["title"]).To(Equal(title))
			Expect(*github.commits[github.branches[branch]].files["go.mod"]).To(Equal("go 9.9.9"))
			Expect(propose(ctx)).To(BeEmpty())
		})

		DescribeTable("recovers in the next run if it can't replace it", func(ctx SpecContext, request string) {
			putGo("9.9.10")
			github.fail = request
			Expect(p.proposeAll(ctx, dir)).NotTo(Succeed())
			github.fail = ""
			propose(ctx)
			Expect(github.items[0]["title"]).To(Equal("chore: update Go to 9.9.10"))
			Expect(*github.commits[github.branches[branch]].files["go.mod"]).To(Equal("go 9.9.10"))
		},
			Entry("because of the branch", "PATCH /git/refs/heads/bot/go"),
			Entry("because of the text", "PATCH /pulls/1"),
		)

		DescribeTable("doesn't touch a branch that somebody has pushed to", func(ctx SpecContext, commit fakeCommit) {
			push(commit)
			putGo("9.9.10")
			Expect(propose(ctx)).To(BeEmpty())
			put("go", update{}, nil)
			Expect(propose(ctx)).To(BeEmpty())
		},
			Entry("as themselves", fakeCommit{author: person, committer: person, verified: true}),
			Entry("on GitHub's website", fakeCommit{author: person, committer: "web-flow", verified: true}),
			Entry("after git commit --amend, which keeps the bot as author", fakeCommit{author: bot, committer: person, verified: true}),
			Entry("with the names of the bot and GitHub", fakeCommit{author: bot, committer: "web-flow"}),
		)

		It("leaves it open while a newer version can't be used", func(ctx SpecContext) {
			put("go", update{Waiting: true}, nil)
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("closes it if it isn't needed any more, and can open it again", func(ctx SpecContext) {
			put("go", update{}, nil)
			propose(ctx)
			Expect(github.items[0]["state"]).To(Equal("closed"))
			Expect(github.comments[1]).To(HaveLen(1))
			Expect(github.branches).NotTo(HaveKey(branch))

			putGo("9.9.9")
			propose(ctx)
			Expect(github.items).To(HaveLen(2))
		})

		It("deletes the branch after the merge", func(ctx SpecContext) {
			github.merge(1)
			put("go", update{}, nil)
			Expect(propose(ctx)).To(Equal([]string{"DELETE /git/refs/heads/bot/go"}))
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("goes on after the merge of somebody's commits", func(ctx SpecContext) {
			push(fakeCommit{author: person, verified: true})
			github.merge(1)
			putGo("9.9.10")
			Expect(propose(ctx)).To(Equal([]string{"PATCH /git/refs/heads/bot/go", "POST /pulls"}))
		})

		It("opens another one if somebody takes the merge back", func(ctx SpecContext) {
			github.merge(1)
			propose(ctx)
			Expect(github.items).To(HaveLen(2))
		})

		It("is turned down when somebody closes it, until there is a newer version", func(ctx SpecContext) {
			github.items[0]["state"] = "closed"
			Expect(propose(ctx)).To(BeEmpty())
			delete(github.branches, branch)
			Expect(propose(ctx)).To(BeEmpty())

			putGo("9.9.10")
			propose(ctx)
			Expect(github.items).To(HaveLen(2))
			// The older one is still turned down if the newer one disappears.
			github.items[1]["state"] = "closed"
			putGo("9.9.9")
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("uses the branch of a closed one again", func(ctx SpecContext) {
			github.items[0]["state"] = "closed"
			putGo("9.9.10")
			Expect(propose(ctx)).To(Equal([]string{"PATCH /git/refs/heads/bot/go", "POST /pulls"}))
		})

		It("asks for help if a closed one has commits of somebody else", func(ctx SpecContext) {
			github.items[0]["state"] = "closed"
			push(fakeCommit{author: person, verified: true})
			putGo("9.9.10")
			Expect(propose(ctx)).To(Equal([]string{"POST /issues"}))
			Expect(github.items[1]["body"]).To(ContainSubstring("The branch `bot/go` has commits of somebody else"))
		})
	})

	It("ignores pull requests of other users, even with our marker", func(ctx SpecContext) {
		push(fakeCommit{author: person, verified: true})
		github.add(person, map[string]any{"head": branch, "base": "main", "body": marker{versions: "Go 9.9.9"}.String()})
		put("go", update{}, nil)
		Expect(propose(ctx)).To(BeEmpty())

		github.items[0]["state"] = "closed"
		delete(github.branches, branch)
		putGo("9.9.9")
		Expect(propose(ctx)).To(Equal([]string{"POST /git/refs", "POST /pulls"}), "only our own one can be turned down")
	})

	It("says if it can't open the pull request", func(ctx SpecContext) {
		putGo("9.9.9")
		github.fail = "POST /pulls"
		Expect(p.proposeAll(ctx, dir)).To(MatchError(ContainSubstring("422")))
		Expect(github.items[0]["body"]).To(ContainSubstring("**go:** This failed:"))
	})

	DescribeTable("refuses files that don't belong to the update", func(ctx SpecContext, result update, files map[string]string, message string) {
		result.Versions = "Go 9.9.9"
		put("go", result, files)
		Expect(p.proposeAll(ctx, dir)).To(MatchError(ContainSubstring(message)))
		Expect(github.branches).To(HaveLen(1))
	},
		Entry("a changed one", update{}, map[string]string{"go.mod": "", ".github/workflows/ci.yaml": ""}, "must not change .github/workflows/ci.yaml"),
		Entry("a deleted one", update{Deleted: []string{"LICENSE"}}, nil, "must not delete LICENSE"),
	)

	It("refuses a symbolic link", func(ctx SpecContext) {
		putGo("9.9.9")
		file := filepath.Join(dir, "go", filesDir, "go.mod")
		Expect(os.Remove(file)).To(Succeed())
		Expect(os.Symlink("/etc/hosts", file)).To(Succeed())
		Expect(p.proposeAll(ctx, dir)).To(MatchError(ContainSubstring("must not change go.mod")))
	})

	Describe("the issue", func() {
		broken := func(message string) {
			GinkgoHelper()
			put("tools", update{Error: message}, nil)
		}
		failing := func(ctx context.Context) []string {
			GinkgoHelper()
			github.writes = nil
			Expect(p.proposeAll(ctx, dir)).NotTo(Succeed())
			return github.writes
		}

		It("has the failed checks and the decisions, while the other updates go on", func(ctx SpecContext) {
			putGo("9.9.9")
			broken("x@v1 answered 500")
			put("driver", update{Notes: []string{"Decide."}}, nil)
			Expect(os.RemoveAll(filepath.Join(dir, "gardener"))).To(Succeed())

			github.writes = nil
			Expect(p.proposeAll(ctx, dir)).To(MatchError(And(ContainSubstring("tools: x@v1 answered 500"), ContainSubstring("gardener: the check didn't finish"))))
			Expect(github.writes).To(Equal([]string{"POST /git/refs", "POST /pulls", "POST /issues"}))
			Expect(github.items[1]).To(HaveKeyWithValue("title", issueTitle))
			Expect(github.items[1]["body"]).To(And(
				ContainSubstring("**tools:** This failed:\n~~~~\ntools: x@v1 answered 500\n~~~~"),
				ContainSubstring("**gardener:** This failed:"),
				ContainSubstring("**driver:** Decide."),
			))
		})

		It("changes with its content, and closes itself", func(ctx SpecContext) {
			broken("one")
			Expect(failing(ctx)).To(Equal([]string{"POST /issues"}))
			Expect(failing(ctx)).To(BeEmpty())
			broken("two")
			Expect(failing(ctx)).To(Equal([]string{"POST /issues/1/comments", "PATCH /issues/1"}))
			Expect(github.items[0]["body"]).To(ContainSubstring("two"))
			Expect(github.comments[1]).To(ConsistOf(And(ContainSubstring("This is new"), ContainSubstring("two"))))

			put("tools", update{}, nil)
			Expect(propose(ctx)).To(Equal([]string{"PATCH /issues/1"}))
			Expect(github.items[0]["state"]).To(Equal("closed"))

			broken("two")
			Expect(failing(ctx)).To(Equal([]string{"POST /issues"}), "nobody has turned it down")
		})

		It("stays closed until something changes", func(ctx SpecContext) {
			broken("one")
			failing(ctx)
			github.items[0]["state"] = "closed"
			Expect(failing(ctx)).To(BeEmpty())
			broken("two")
			Expect(failing(ctx)).To(Equal([]string{"POST /issues"}))
		})

		It("goes back to closed after a short failure", func(ctx SpecContext) {
			put("driver", update{Notes: []string{"Decide."}}, nil)
			propose(ctx)
			github.items[0]["state"] = "closed"
			broken("one")
			failing(ctx)
			Expect(github.items).To(HaveLen(2))

			put("tools", update{}, nil)
			Expect(propose(ctx)).To(Equal([]string{"PATCH /issues/2"}))
			Expect(github.items[1]["state"]).To(Equal("closed"))
			Expect(propose(ctx)).To(BeEmpty())
		})

		It("writes the comment in the next run if that failed", func(ctx SpecContext) {
			broken("one")
			failing(ctx)
			broken("two")
			github.fail = "POST /issues/1/comments"
			failing(ctx)
			Expect(github.comments[1]).To(BeEmpty())
			github.fail = ""
			failing(ctx)
			Expect(github.comments[1]).To(ConsistOf(ContainSubstring("two")))
			Expect(failing(ctx)).To(BeEmpty())
		})

		It("doesn't announce an old entry again because of its line breaks", func(ctx SpecContext) {
			broken("answered 502: bad\r\ngateway")
			failing(ctx)
			// This is what remains after somebody has changed the text on the website.
			github.items[0]["body"] = strings.ReplaceAll(unixLines(github.items[0]["body"].(string)), "\n", "\r\n")
			put("driver", update{Notes: []string{"Decide."}}, nil)
			failing(ctx)
			Expect(github.comments[1]).To(ConsistOf(And(ContainSubstring("Decide."), Not(ContainSubstring("gateway")))))
		})

		It("writes no comment if something is only gone", func(ctx SpecContext) {
			broken("one")
			put("driver", update{Notes: []string{"Decide."}}, nil)
			failing(ctx)
			put("tools", update{}, nil)
			Expect(propose(ctx)).To(Equal([]string{"PATCH /issues/1"}))
			Expect(github.comments).To(BeEmpty())
		})

		It("isn't one that somebody else has opened", func(ctx SpecContext) {
			github.add(person, map[string]any{"title": issueTitle, "body": "x"})
			Expect(propose(ctx)).To(BeEmpty())
			broken("one")
			Expect(failing(ctx)).To(Equal([]string{"POST /issues"}))
		})
	})
})

var _ = Describe("marker", func() {
	It("survives the way through a pull request", func() {
		m := marker{"Helm v4.0.0, kind v1.0.0", hashOf(nil), "0123abc"}
		Expect(markerOf("Text\n" + footer("https://run") + m.String())).To(Equal(m))
		// GitHub can change the line breaks.
		Expect(markerOf(strings.ReplaceAll("Text"+m.String(), "\n", "\r\n"))).To(Equal(m))
	})

	It("needs no commit, because an issue has none", func() {
		m := marker{versions: "issue", content: "x"}
		Expect(markerOf("Text" + m.String())).To(Equal(m))
	})

	It("is the last one, because upstream can write one into the text", func() {
		Expect(markerOf(marker{"fake", "x", "1"}.String() + "\nText" + marker{"real", "y", "2"}.String())).To(Equal(marker{"real", "y", "2"}))
	})

	It("tells an empty file from a deleted one", func() {
		Expect(hashOf(map[string][]byte{"a": {}})).NotTo(Equal(hashOf(map[string][]byte{"a": nil})))
	})
})

var _ = Describe("codeBlock", func() {
	It("can't be left", func() {
		for length := 3; length < 15; length++ {
			Expect(codeBlock("a\n" + strings.Repeat("~", length) + "\n@user")).To(Equal("~~~~\na\n~~\n@user\n~~~~"))
		}
	})
})

var _ = Describe("run", func() {
	It("rejects unknown commands", func(ctx SpecContext) {
		Expect(run(ctx, nil, GinkgoWriter)).To(MatchError(ContainSubstring("compute or propose")))
		Expect(run(ctx, []string{"publish"}, GinkgoWriter)).To(MatchError(ContainSubstring("publish")))
		Expect(run(ctx, []string{"compute"}, GinkgoWriter)).To(MatchError(ContainSubstring("name of one update")))
	})

	It("doesn't pass the token to other commands", func(ctx SpecContext) {
		GinkgoT().Setenv("GITHUB_TOKEN", "secret")
		Expect(run(ctx, []string{"publish"}, GinkgoWriter)).NotTo(Succeed())
		Expect(os.Getenv("GITHUB_TOKEN")).To(BeEmpty())
	})

	It("shows the end of what a failed command prints", func(ctx SpecContext) {
		_, err := runCommand(ctx, ".", "go", "no-such-command")
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		Expect(errors.Unwrap(err)).To(HaveOccurred())
		Expect(fmt.Sprint(err)).To(HavePrefix("go no-such-command: "))
	})

	It("leaves out the downloads, because their order changes", func(ctx SpecContext) {
		output, err := runCommand(ctx, ".", "printf", `go: downloading b v1\nerror\ngo: downloading a v1\n`)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(Equal("error\n"))
	})
})
