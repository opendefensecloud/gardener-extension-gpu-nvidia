// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Command updates looks for newer versions of what this repo uses, and opens pull requests for them. The design is in
// docs/superpowers/specs/2027-01-01-daily-update-design.md. Run it in the root of the repo.
//
//	go run ./hack/updates compute gardener
//
// changes the files of the repo to the newest version and prints what to check. The other names are driver, go,
// gpu-operator and tools. It only reads public data. With --out, it also writes the changed files and the text for the
// pull request to a directory.
//
//	go run ./hack/updates propose --in updates
//
// opens, changes or closes the pull requests on GitHub, and an issue for what a person must decide. Only the workflow
// "Daily update" runs it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("use compute or propose")
	}
	// The commands that compute runs don't need the token.
	token := os.Getenv("GITHUB_TOKEN")
	if err := os.Unsetenv("GITHUB_TOKEN"); err != nil {
		return err
	}

	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "compute":
		outDir := flags.String("out", "", "directory for the changed files and the text of the pull request")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return errors.New("compute needs the name of one update")
		}
		c := checkout{dir: ".", from: upstream, now: time.Now(), token: token, run: runCommand}
		return compute(ctx, c, flags.Arg(0), *outDir, out)

	case "propose":
		inDir := flags.String("in", "updates", "directory with the results of compute")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		server, repository := os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY")
		return proposer{
			api:        os.Getenv("GITHUB_API_URL") + "/repos/" + repository,
			token:      token,
			repository: repository,
			base:       os.Getenv("GITHUB_REF_NAME"),
			commit:     os.Getenv("GITHUB_SHA"),
			runURL:     fmt.Sprintf("%s/%s/actions/runs/%s", server, repository, os.Getenv("GITHUB_RUN_ID")),
			out:        out,
		}.proposeAll(ctx, *inDir)

	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

var downloads = regexp.MustCompile(`(?m)^go: downloading .*\n`)

// runCommand runs a command in a directory and returns what it prints. The error contains the end of that.
func runCommand(ctx context.Context, dir, name string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = dir
	// A new version of Gardener can need a newer Go than the one that runs this.
	command.Env = append(os.Environ(), "GOTOOLCHAIN=auto")
	content, err := command.CombinedOutput()
	// These lines have another order every time, so the same error would look like a new one.
	output := downloads.ReplaceAllString(string(content), "")
	if err != nil {
		tail := output[max(0, len(output)-2000):]
		return output, fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.ToValidUTF8(tail, ""))
	}
	return output, nil
}
