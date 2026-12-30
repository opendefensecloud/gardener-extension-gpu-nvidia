// SPDX-FileCopyrightText: Contributors to the gardener-extension-gpu-nvidia project
// SPDX-License-Identifier: Apache-2.0

// Command release checks and describes a release. Run it in the root of the repo.
//
//	go run ./hack/release exceptions
//
// checks the exceptions for known vulnerabilities in .grype.yaml and lists them. It fails if one has no reason or no
// expiry date, or has expired, and if the file has a setting that isn't known here. CI, the release and the daily scan
// run it.
//
//	go run ./hack/release notes --tag v0.1.0 --image-digest sha256:...
//
// prints the release notes. It fails and names what is missing if a flag has no value. It also lists exceptions that have
// expired, because the release checks them earlier.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

func main() {
	if err := run(".", os.Args[1:], time.Now(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run executes one task. repo is the root of the repo.
func run(repo string, args []string, now time.Time, out io.Writer) error {
	task := ""
	if len(args) > 0 {
		task = args[0]
	}

	var text string
	var err error
	switch task {
	case "exceptions":
		text, err = listExceptions(repo, now)
	case "notes":
		text, err = notes(repo, args[1:])
	default:
		return errors.New("name a task: exceptions or notes")
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, text)
	return err
}
