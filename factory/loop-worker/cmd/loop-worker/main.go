// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Command loop-worker is the one service of the spike. `serve` turns on any of four roles: the GitHub
// webhook receiver, the JetStream consumer, the Temporal worker and the read-only UI. The other
// subcommands drive the scripted tests.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loop-worker serve|launcher-shim|probe|send|replay|applied|triage-seed|stalled|gh [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(ctx, os.Args[2:])
	case "launcher-shim":
		err = shim(ctx, os.Args[2:])
	case "probe":
		err = probe(ctx, os.Args[2:])
	case "send":
		err = send(ctx, os.Args[2:])
	case "replay":
		err = replay(ctx, os.Args[2:])
	case "gh":
		err = ghCmd(ctx, os.Args[2:])
	case "apps-check":
		err = appsCheck(ctx, os.Args[2:])
	case "stack-start":
		err = stackStart(ctx, os.Args[2:])
	case "push":
		err = pushCmd(ctx, os.Args[2:])
	case "stalled":
		err = stalled(ctx, os.Args[2:])
	case "applied":
		err = applied(ctx, os.Args[2:])
	case "load":
		err = loadCmd(ctx, os.Args[2:])
	case "triage-seed":
		err = triageSeed(ctx, os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loop-worker:", err)
		os.Exit(1)
	}
}
