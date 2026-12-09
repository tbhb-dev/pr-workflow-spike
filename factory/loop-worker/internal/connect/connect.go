// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package connect reads one secret field from a 1Password Connect server over its REST API. The
// Connect token comes from a macOS keychain item or SPIKE_CONNECT_TOKEN_FILE; the endpoints from
// SPIKE_CONNECT_ENDPOINTS. Values stay in memory: nothing here writes a
// file, logs a value, or puts a token or a field value in an error.
package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Client is a Connect API client with ordered endpoint failover.
type Client struct {
	Token     string
	Endpoints []string
	HTTP      *http.Client
}

// FromHost builds a client from this host's own setup: the keychain token and the configured endpoints.
func FromHost() (*Client, error) {
	tok, err := hostToken()
	if err != nil {
		return nil, err
	}
	eps := endpoints()
	if len(eps) == 0 {
		return nil, errors.New("connect: no endpoints (set SPIKE_CONNECT_ENDPOINTS)")
	}
	return &Client{Token: tok, Endpoints: eps}, nil
}

func hostToken() (string, error) {
	if f := os.Getenv("SPIKE_CONNECT_TOKEN_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil || strings.TrimSpace(string(b)) == "" {
			return "", errors.New("connect: cannot read the token file")
		}
		return strings.TrimSpace(string(b)), nil
	}
	// A keychain with an empty password: unlocking it holds no secret. Names come from the environment.
	kc, svc, acct := os.Getenv("SPIKE_CONNECT_KEYCHAIN"), os.Getenv("SPIKE_CONNECT_KEYCHAIN_SERVICE"), os.Getenv("SPIKE_CONNECT_KEYCHAIN_ACCOUNT")
	if kc == "" || svc == "" || acct == "" {
		return "", errors.New("connect: set SPIKE_CONNECT_TOKEN_FILE, or SPIKE_CONNECT_KEYCHAIN, _SERVICE and _ACCOUNT")
	}
	_ = exec.Command("security", "unlock-keychain", "-p", "", kc).Run()
	out, err := exec.Command("security", "find-generic-password", "-s", svc, "-a", acct, "-w", kc).Output()
	v := strings.TrimSpace(string(out))
	if err != nil || v == "" {
		return "", errors.New("connect: no Connect token in this user's keychain")
	}
	return v, nil
}

func endpoints() []string {
	var raw []string
	if v := os.Getenv("SPIKE_CONNECT_ENDPOINTS"); v != "" {
		raw = strings.Split(v, ",")
	}
	var out []string
	for _, e := range raw {
		if e = strings.TrimRight(strings.TrimSpace(e), "/"); e != "" {
			out = append(out, e)
		}
	}
	return out
}

// get tries each endpoint in turn on a connection error or 5xx; any other answer is final.
func (c *Client) get(ctx context.Context, path string, out any) error {
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	var last error = errors.New("connect: no endpoint answered")
	for _, ep := range c.Endpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep+path, nil)
		if err != nil {
			return errors.New("connect: bad endpoint")
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		resp, err := hc.Do(req)
		if err != nil {
			last = errors.New("connect: endpoint unreachable")
			continue
		}
		func() {
			defer resp.Body.Close()
			switch {
			case resp.StatusCode >= 500:
				last = fmt.Errorf("connect: HTTP %d", resp.StatusCode)
			case resp.StatusCode != 200:
				last = fmt.Errorf("connect: HTTP %d for %s", resp.StatusCode, strings.SplitN(path, "?", 2)[0])
				ep = ""
			default:
				if json.NewDecoder(resp.Body).Decode(out) != nil {
					last = errors.New("connect: bad response")
					ep = ""
				} else {
					last = nil
				}
			}
		}()
		if last == nil || ep == "" {
			return last
		}
	}
	return last
}

type obj map[string]any

func one(ctx context.Context, c *Client, path, what string) (string, error) {
	var l []obj
	if err := c.get(ctx, path, &l); err != nil {
		return "", err
	}
	if len(l) != 1 {
		return "", fmt.Errorf("connect: %s: want 1 match, got %d", what, len(l))
	}
	id, _ := l[0]["id"].(string)
	return id, nil
}

// Fields returns the named fields of an item, by field label. Missing or empty fields are an error.
func (c *Client) Fields(ctx context.Context, vault, item string, labels ...string) (map[string]string, error) {
	vid, err := one(ctx, c, "/v1/vaults?filter="+url.QueryEscape(`name eq "`+vault+`"`), "vault "+vault)
	if err != nil {
		return nil, err
	}
	iid, err := one(ctx, c, "/v1/vaults/"+vid+"/items?filter="+url.QueryEscape(`title eq "`+item+`"`), "item "+item)
	if err != nil {
		return nil, err
	}
	var full struct {
		Fields []struct {
			Label string `json:"label"`
			Value string `json:"value"`
		} `json:"fields"`
	}
	if err := c.get(ctx, "/v1/vaults/"+vid+"/items/"+iid, &full); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range labels {
		for _, f := range full.Fields {
			if f.Label == l && strings.TrimSpace(f.Value) != "" {
				out[l] = f.Value
			}
		}
		if out[l] == "" {
			return nil, fmt.Errorf("connect: field %q missing or empty in item %q", l, item)
		}
	}
	return out, nil
}

var pemRE = regexp.MustCompile(`-----BEGIN ([A-Z ]+)-----([\s\S]+?)-----END [A-Z ]+-----`)

// RebuildPEM re-lines a PEM that a concealed field may have flattened onto one line.
func RebuildPEM(raw string) string {
	m := pemRE.FindStringSubmatch(raw)
	if m == nil {
		return raw
	}
	body := strings.Join(strings.Fields(m[2]), "")
	var b strings.Builder
	b.WriteString("-----BEGIN " + m[1] + "-----\n")
	for len(body) > 0 {
		n := min(64, len(body))
		b.WriteString(body[:n] + "\n")
		body = body[n:]
	}
	b.WriteString("-----END " + m[1] + "-----\n")
	return b.String()
}
