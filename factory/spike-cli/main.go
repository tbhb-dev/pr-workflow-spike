// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Command spike is the agent's side of the agent API: it reports progress, signals and verdicts to the
// service over HTTP and asks it for the next step. It never talks to GitHub.
package main

import (
	"net/http"
	"os"
	"time"
)

func main() {
	env := Env{
		URL:   os.Getenv("SPIKE_SERVICE_URL"),
		Token: os.Getenv("SPIKE_RUN_TOKEN"),
		Key:   os.Getenv("SPIKE_RUN_KEY"),
	}
	os.Exit(Run(os.Args[1:], env, &http.Client{Timeout: 30 * time.Second}, os.Stdout, os.Stderr))
}
