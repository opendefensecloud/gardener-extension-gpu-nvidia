# Design: the daily update

Status: approved by the maintainer on 2027-01-02. Points marked *(author's call)* were not discussed before they were built. The maintainer looked at them afterwards and kept them.

## Intent

The extension pins the GPU Operator, the driver images, Gardener and its tools. A pin that nobody raises gets old: new Garden Linux versions have no driver, fixed vulnerabilities stay in the image, and landscapes with a new Gardener wait for us. Once a day, a workflow looks for newer versions and opens a pull request for each kind of update. A person decides what gets merged.

### Goals

- A new driver image, GPU Operator, Gardener, Go or tool leads to a pull request within about three days, with everything changed that depends on the version: generated files, digests, tests and texts.
- The pull request says what to check before the merge.
- CI runs on it like on any other pull request, after one click by a maintainer.
- It needs no account, token or app that somebody has to create or renew.

### Non-goals

- Merging or releasing by itself *(author's call)*. Each of these updates changes what runs on GPU nodes or who can install the extension, and no test here has a GPU.
- Updating shoots or landscapes. They take a release of this extension when their operators want it.

### What would make this a failure

- It opens the same pull request again after somebody has closed it.
- It overwrites commits that somebody added to fix an update.
- It stops working without anybody noticing.
- Code from a new version runs in a job that can write to the repo.

## Approaches

| Approach | Trade-off |
|---|---|
| **A. Dependabot for what it can do, and our own command for the rest (chosen)** | Needs only one setting of the repo, which is on already. Our command knows how the versions depend on each other. It is code that we have to maintain. |
| B. Renovate | Finds versions well. But it can't generate the list of driver images or render the chart without its own runner, and its app needs write access to the repo from somebody who owns the organization. |
| C. Only Dependabot | Knows nothing about the chart archive, the driver images, the minimum gardenlet or the tools in scripts. |

## What gets updated

| Branch | Content | Source |
|---|---|---|
| `bot/gpu-operator` | The chart of the GPU Operator, its digest, the rendered manifests, the notice | NVIDIA's Helm repository |
| `bot/driver` | The installer release and the list of Garden Linux versions with a driver image | GitHub releases of the installer, and what `hack/osversions` reads |
| `bot/gardener` | Gardener's library with all Go modules that it needs, and the minimum gardenlet | GitHub releases, Go module proxy |
| `bot/go` | The Go version in `go.mod` and the builder image | go.dev, Docker Hub |
| `bot/tools` | Everything in `hack/tools.env`: linter, vulnerability check, Helm, kind, kubectl, BuildKit, test API server | GitHub releases, Go module proxy, dl.k8s.io, Docker Hub |
| Dependabot | GitHub Actions and the base image of our image | |

- **Go modules:** every direct dependency of ours is also one of Gardener's, so they only move together with Gardener. For vulnerabilities, Dependabot's security updates are on, and the daily scan reports what it finds.
- **Only final releases count, and only after two days** *(author's call)*. Broken releases are often replaced within a day. Sources without a date are exempt: Go, kubectl and the test API server. For the vulnerability check, only the date of the commit is known, which can be older than the release. GitHub Actions wait 7 days, because they run in the release with write access, and a stolen one is usually found within days.
- **Never downwards.** A version that disappears upstream changes nothing here.
- **Tools stay on their major version.** A new one is reported. If one source of a tool fails, no tool is updated in that run. Otherwise, a pull request that somebody has closed would come back with fewer tools.
- **Another digest for the same version is no update.** The daily scan reports it for driver images, because it can also mean that somebody has replaced them. An open pull request gets the new digest, though, and then CI needs another approval. This mostly happens with the image of Go, which Docker builds again from time to time.
- **The driver stays on its branch.** 580 was chosen because of its long support. Some releases of the installer leave a branch out, so the update takes the newest one that has ours. When the installer offers a newer long-term branch, the update reports it and a person decides.
- **Another major version of Garden Linux** is reported as well, because it needs a change in `hack/osversions`.
- **Go follows Gardener to another minor version,** but takes its newest patch. Gardener often asks for an older one with known vulnerabilities.
- **An update of Gardener raises the minimum gardenlet,** as Gardener's version skew policy demands. The pull request says so, because a release with it excludes landscapes that haven't updated yet.
- The mock GPU for the test that doesn't block anything isn't covered. Its settings are copied from a guide, so a new version needs a person.

## How it works

Two jobs, so that the one with write access touches nothing that comes from the internet except for the result:

1. **compute** runs once per branch, with a token that can only read. It changes the files in a checkout of `main` with `go run ./hack/updates compute <name>`, and saves the changed files with a title and a text. It downloads new versions, but runs none of them, except for a newer Go if Gardener needs it.
2. **propose** has the token that can write. It starts from a new checkout and accepts only files that belong to the branch. Through GitHub's API, it creates the commit, the branch and the pull request.

Anybody can run the first step by hand. It then changes the working tree, which replaces the manual steps in the README.

### Rules for the pull requests

- At most one per branch. If there is something newer, the branch is replaced.
- **Closing one turns it down.** It comes back only with another version.
- **If somebody has pushed to the branch, the update leaves it alone.** So it is fine to fix the code there, for example after a change in Gardener's library.
- If `main` already has the update, the pull request is closed.
- **A branch is ours if the workflow is the author of its last commit, and GitHub itself is the committer and has signed it.** The author alone isn't enough, because `git commit --amend` keeps it. Nobody else can make such a commit. So the command needs no memory, and a run can go on where another one has failed.
- Only runs on `main` write anything.

### When it runs

The schedule says 03:43 UTC, but GitHub starts scheduled runs when it has room. In the first days of this repo, they came seven to eight hours late. That doesn't matter here, because no step depends on the time of day.

### CI

GitHub creates the usual CI runs for a pull request of a workflow, but holds them until somebody with write access selects "Approve workflows to run". This applies again after each change of the branch. The text of the pull request says so.

Two ways around it were rejected *(author's call)*:

- Starting CI with `workflow_dispatch`: these checks don't count for the rules of `main`, so CI would run twice.
- Reporting their result as a commit status, or using the token of an app or a person: this removes the approval that GitHub put there on purpose. The second one also needs a secret that somebody must renew.

### When something goes wrong

One broken source doesn't stop the other updates. The workflow fails, and an issue says which check failed and why. If a new version only breaks our tests, there still is a pull request, and it says so. Somebody can fix the code on its branch. The issue also has what a person must decide, such as a new driver branch. It closes itself when nothing is left. If somebody closes it, it stays closed until there is something new.

## Testing

- The command runs against fake servers and a copy of the real files of this repo. So if somebody rewrites a text that the update must change, CI fails at once, and not in some later run.
- The step that writes runs against a fake GitHub that records every request.
- Right after the merge, one run on GitHub with old versions on a test branch shows the whole way up to the pull request. This can't happen earlier, because GitHub only starts such a workflow if the default branch has it. The test branch needs its own version of the condition in the job `propose`, and its pull requests and `bot/*` branches must be deleted afterwards.
