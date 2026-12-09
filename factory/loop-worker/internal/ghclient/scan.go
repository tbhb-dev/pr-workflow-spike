// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// mutationRe matches anywhere, so a comment, an alias or a second operation still counts.
var mutationRe = regexp.MustCompile(`(?i)mutation`)

// Scanner scans text for secrets. A nil error means clean.
type Scanner interface {
	Scan(ctx context.Context, text string) error
}

// gitleaksScanner runs `gitleaks stdin --no-banner --redact --exit-code 1`.
// The binary path comes from SPIKE_GITLEAKS (default: gitleaks on PATH); the
// arguments are fixed and the text goes on stdin, never argv.
type gitleaksScanner struct{}

func (gitleaksScanner) Scan(ctx context.Context, text string) error {
	bin := os.Getenv("SPIKE_GITLEAKS")
	if bin == "" {
		bin = "gitleaks"
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "stdin", "--no-banner", "--redact", "--exit-code", "1")
	cmd.Stdin = strings.NewReader(text)
	err := cmd.Run() // output is dropped: even redacted, it is not ours to relay
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return errors.New("gitleaks reported a finding")
	}
	return errors.New("gitleaks did not run cleanly")
}

// strs appends every string in v (map keys too, any depth).
func strs(v any, out *[]string) {
	switch t := v.(type) {
	case string:
		*out = append(*out, t)
	case map[string]any:
		for k, x := range t {
			*out = append(*out, k)
			strs(x, out)
		}
	case []any:
		for _, x := range t {
			strs(x, out)
		}
	}
}

// gate scans every string in the JSON payload; any error refuses the write.
func (c *Client) gate(ctx context.Context, payload []byte) error {
	var v any
	if err := json.Unmarshal(payload, &v); err != nil {
		return &SecretRefused{"cannot scan: body is not JSON"}
	}
	var texts []string
	strs(v, &texts)
	if len(texts) == 0 {
		return nil
	}
	if err := c.scanner.Scan(ctx, strings.Join(texts, "\n\n")); err != nil {
		return &SecretRefused{err.Error()}
	}
	return nil
}
