// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// Exit codes follow the repository's shared classes: 0 success, 1 other failure, 4 missing or refused credentials.
const (
	exitOK   = 0
	exitFail = 1
	exitAuth = 4
)

// Env is the process environment the commands read, injected so tests need no real one.
type Env struct{ URL, Token, ID string }

// Doer is the HTTP client surface.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// cliError is a failure with a stable code and exit status.
type cliError struct {
	code string
	msg  string
	exit int
}

func (e *cliError) Error() string { return e.msg }

func fail(code string, exit int, format string, a ...any) *cliError {
	return &cliError{code: code, msg: fmt.Sprintf(format, a...), exit: exit}
}

// request is a parsed command: what to send, and how to print the reply.
type request struct {
	method, path string
	body         map[string]string
}

var (
	signalKinds  = []string{"ready-for-review", "fix-pushed", "needs-human"}
	verdictKinds = []string{"approve", "request-changes"}
)

const usage = `usage: spike <command>

  spike progress MSG
  spike signal ready-for-review|fix-pushed|needs-human [--note TEXT]
  spike verdict approve|request-changes --note TEXT
  spike next

environment: SPIKE_SERVICE_URL, SPIKE_RUN_ID, SPIKE_RUN_TOKEN`

// Run executes one invocation and returns the exit status. It is the only place that writes output.
func Run(args []string, env Env, hc Doer, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprintln(stdout, usage)
		return exitOK
	}
	out, err := run(args, env, hc)
	if err != nil {
		ce, ok := err.(*cliError)
		if !ok {
			ce = fail("failed", exitFail, "%v", err)
		}
		fmt.Fprintf(stderr, "error: %s: %s\n", ce.code, strings.ReplaceAll(ce.msg, "\n", " "))
		return ce.exit
	}
	fmt.Fprintln(stdout, out)
	return exitOK
}

func run(args []string, env Env, hc Doer) (string, error) {
	req, err := parse(args)
	if err != nil {
		return "", err
	}
	// Credentials are read after parsing so that usage errors do not depend on the environment.
	if env.URL == "" || env.Token == "" || env.ID == "" {
		return "", fail("missing-credentials", exitAuth, "SPIKE_SERVICE_URL, SPIKE_RUN_ID and SPIKE_RUN_TOKEN must all be set")
	}
	return send(req, env, hc)
}

// parse turns arguments into a request without reading the environment or the network.
func parse(args []string) (request, error) {
	if len(args) == 0 {
		return request{}, fail("usage", exitFail, "a command is required (progress, signal, verdict, next)")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "progress":
		if len(rest) != 1 || rest[0] == "" {
			return request{}, fail("usage", exitFail, "usage: spike progress MSG")
		}
		return request{"POST", "/agent/v1/progress", map[string]string{"message": rest[0]}}, nil
	case "signal":
		kind, note, err := kindAndNote(cmd, rest, signalKinds, false)
		return request{"POST", "/agent/v1/signal", map[string]string{"kind": kind, "note": note}}, err
	case "verdict":
		kind, note, err := kindAndNote(cmd, rest, verdictKinds, true)
		return request{"POST", "/agent/v1/verdict", map[string]string{"kind": kind, "note": note}}, err
	case "next":
		if len(rest) != 0 {
			return request{}, fail("usage", exitFail, "usage: spike next")
		}
		return request{method: "GET", path: "/agent/v1/next"}, nil
	}
	return request{}, fail("usage", exitFail, "unknown command %q", cmd)
}

// kindAndNote reads "<kind> [--note TEXT]"; the kind comes first so a note may start with a dash.
func kindAndNote(cmd string, rest, kinds []string, needNote bool) (kind, note string, err error) {
	u := fmt.Sprintf("usage: spike %s %s --note TEXT", cmd, strings.Join(kinds, "|"))
	if len(rest) == 0 {
		return "", "", fail("usage", exitFail, "%s", u)
	}
	kind = rest[0]
	ok := false
	for _, k := range kinds {
		ok = ok || k == kind
	}
	if !ok {
		return "", "", fail("usage", exitFail, "unknown %s %q; %s", cmd, kind, u)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&note, "note", "", "")
	if err := fs.Parse(rest[1:]); err != nil || fs.NArg() != 0 {
		return "", "", fail("usage", exitFail, "%s", u)
	}
	if needNote && note == "" {
		return "", "", fail("usage", exitFail, "a %s needs --note TEXT", cmd)
	}
	return kind, note, nil
}

func send(r request, env Env, hc Doer) (string, error) {
	var body io.Reader
	if r.body != nil {
		b, _ := json.Marshal(r.body)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(r.method, strings.TrimRight(env.URL, "/")+r.path, body)
	if err != nil {
		return "", fail("bad-url", exitFail, "SPIKE_SERVICE_URL: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+env.Token)
	req.Header.Set("X-Spike-Run-Id", env.ID)
	if tp := os.Getenv("SPIKE_TRACEPARENT"); tp != "" {
		req.Header.Set("traceparent", tp)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fail("unreachable", exitFail, "%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var reply map[string]string
	_ = json.Unmarshal(data, &reply)
	if resp.StatusCode == http.StatusUnauthorized {
		return "", fail("unauthorized", exitAuth, "%s", reply["message"])
	}
	if resp.StatusCode/100 != 2 {
		code := reply["error"]
		if code == "" {
			code = "http-" + fmt.Sprint(resp.StatusCode)
		}
		return "", fail(code, exitFail, "%s", reply["message"])
	}
	if r.path == "/agent/v1/next" {
		if reply["step"] == "" {
			return "", fail("bad-reply", exitFail, "the service sent no step")
		}
		return reply["step"], nil
	}
	return "ok", nil
}
