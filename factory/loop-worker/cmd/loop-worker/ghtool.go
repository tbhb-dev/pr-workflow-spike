// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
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

// pushCmd is `loop-worker push DIR REFSPEC`: git push origin as the spike's own App. The token goes to git
// through its environment only; nothing is printed.
func pushCmd(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New("usage: loop-worker push DIR REFSPEC")
	}
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	gh, err := newGitHub(ctx, cfg)
	if err != nil {
		return err
	}
	tok, err := gh.Token(ctx)
	if err != nil {
		return err
	}
	hdr := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	cmd := exec.CommandContext(ctx, "git", "-C", args[0], "push", "origin", args[1])
	cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
		"GIT_CONFIG_VALUE_0="+hdr, "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	fmt.Print(string(out))
	return err
}

// appsCheck is `loop-worker apps-check`: for each App the spike uses, mint an installation token in
// process and say whether the installation includes the spike repo. It prints repository counts and a
// yes/no, never a token and never other repository names.
func appsCheck(ctx context.Context, _ []string) error {
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	apps := []struct{ name, ref string }{{"spike", cfg.AppOPRef}, {"reviews", cfg.ReviewsOPRef}, {"auto-reviews", cfg.AutoOPRef}}
	failed := false
	for _, a := range apps {
		if a.ref == "" {
			fmt.Printf("%s: not configured\n", a.name)
			continue
		}
		gh, err := newGitHubApp(ctx, cfg, ghclient.Options{Repo: cfg.Repo}, a.ref)
		if err != nil {
			fmt.Printf("%s: cannot build client: %v\n", a.name, err)
			failed = true
			continue
		}
		v, err := gh.REST(ctx, "GET", "/installation/repositories?per_page=100", nil)
		if err != nil {
			fmt.Printf("%s: token or listing failed: %v\n", a.name, err)
			failed = true
			continue
		}
		m, _ := v.(map[string]any)
		has := false
		rs, _ := m["repositories"].([]any)
		for _, r := range rs {
			if rm, _ := r.(map[string]any); rm["full_name"] == cfg.Repo {
				has = true
			}
		}
		fmt.Printf("%s: installation lists %d repositories; includes %s: %v\n", a.name, len(rs), cfg.Repo, has)
		failed = failed || !has
	}
	if failed {
		return errors.New("at least one App cannot act on " + cfg.Repo)
	}
	return nil
}
