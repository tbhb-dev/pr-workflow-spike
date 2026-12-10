// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Command spike-sli computes the PR workflow's SLIs from the collector's file exports.
//
//	spike-sli [--dir D] [--since 24h] [--slo slo.json] [--conformance f.json] [--now RFC3339] [--json]
//	spike-sli lifecycle|traces --dir D
//	spike-sli suggest [--dir D --slo slo.json | --n N --p P]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/sli"
)

func main() {
	sub := ""
	args := os.Args[1:]
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("spike-sli", flag.ContinueOnError)
	dir := fs.String("dir", "", "otel export directory (holds traces/, metrics/, logs/)")
	since := fs.Duration("since", 0, "only data newer than this (0 = all)")
	slo := fs.String("slo", "slo.json", "SLO file")
	conf := fs.String("conformance", "", "conformance.json (default <dir>/conformance.json)")
	nowS := fs.String("now", "", "evaluation time, RFC3339 (default now)")
	asJSON := fs.Bool("json", false, "JSON output")
	n := fs.Int("n", 0, "suggest: events")
	p := fs.Float64("p", 0, "suggest: baseline")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	now := time.Now()
	if *nowS != "" {
		t, err := time.Parse(time.RFC3339, *nowS)
		if err != nil {
			fmt.Fprintln(os.Stderr, "bad --now:", err)
			os.Exit(2)
		}
		now = t
	}
	if sub == "suggest" && *dir == "" {
		if *n == 0 {
			fmt.Fprintln(os.Stderr, "usage: spike-sli suggest --n N --p P | --dir D --slo F")
			os.Exit(2)
		}
		fmt.Println(sli.SuggestLine("node", int(*p*float64(*n)+0.5), *n))
		return
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "usage: spike-sli [lifecycle|traces|suggest] --dir D [--slo slo.json]")
		os.Exit(2)
	}
	d := sli.Load(*dir, *since, now)
	switch sub {
	case "lifecycle":
		sli.PrintLifecycle(os.Stdout, d)
		return
	case "traces":
		sli.PrintTraces(os.Stdout, d)
		return
	case "", "suggest":
	default:
		fmt.Fprintln(os.Stderr, "unknown subcommand", sub)
		os.Exit(2)
	}
	cfg, err := sli.LoadConfig(*slo)
	if err != nil {
		fmt.Fprintln(os.Stderr, "slo file:", err)
		os.Exit(2)
	}
	var c *[2]int
	cp := *conf
	if cp == "" {
		cp = *dir + "/conformance.json"
	}
	if b, err := os.ReadFile(cp); err == nil {
		var x struct{ Checked, Accepted int }
		if json.Unmarshal(b, &x) == nil {
			c = &[2]int{x.Checked, x.Accepted}
		}
	}
	rep := sli.Build(d, cfg, c, now)
	if sub == "suggest" {
		for _, r := range rep.Rows {
			if r.Kind != "zero" && r.Kind != "conformance" {
				fmt.Println(sli.SuggestLine(r.ID, r.Good, r.Total))
			}
		}
		return
	}
	if *asJSON {
		_ = rep.JSON(os.Stdout)
		if rep.Failed() {
			fmt.Fprintln(os.Stderr, "spike-sli: metrics and events disagree beyond the tolerance ("+rep.Tolerance+")")
			os.Exit(1)
		}
		return
	}
	rep.Print(os.Stdout)
	fmt.Printf("(%d files read, %d bad lines)\n", d.Files, d.BadLines)
	if rep.Failed() {
		fmt.Fprintln(os.Stderr, "spike-sli: metrics and events disagree beyond the tolerance ("+rep.Tolerance+")")
		os.Exit(1)
	}
}
