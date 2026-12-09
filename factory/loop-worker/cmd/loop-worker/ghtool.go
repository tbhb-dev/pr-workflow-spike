// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
)

// ghCmd is `loop-worker gh METHOD PATH [JSONFILE]`: one REST call as the spike's own App, for the scripted
// tests and for one-time checks. It replaces the old helper script that went through another tool.
func ghCmd(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: loop-worker gh METHOD PATH [JSONFILE]")
	}
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	gh, err := newGitHub(ctx, cfg)
	if err != nil {
		return err
	}
	var body any
	if len(args) > 2 {
		b, err := os.ReadFile(args[2])
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &body); err != nil {
			return err
		}
	}
	v, err := gh.REST(ctx, strings.ToUpper(args[0]), args[1], body)
	if err != nil {
		out, _ := json.Marshal(map[string]string{"error": err.Error()})
		fmt.Println(string(out))
		return err
	}
	out, _ := json.Marshal(v)
	fmt.Println(string(out))
	return nil
}
