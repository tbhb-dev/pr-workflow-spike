// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package ghclient is the in-process GitHub client for the loop worker, a Go
// port of the coord Python client (v2).
//
// Rules it keeps:
//   - REST is one request; Paginate is lazy (one page per request, stops when
//     the callback returns ErrStop) and never follows a Link to another host.
//   - Rate limits: a 403/429 with Retry-After waits that long; with
//     x-ratelimit-remaining 0 it waits until x-ratelimit-reset; a message that
//     says "rate limit" or "abuse" (or any 429) waits 60 s, doubling per try.
//     The wait is capped and tries are bounded; past either, RateLimited.
//   - Memo: an identical GET (same path) returns a copy of the first answer
//     for a short TTL; any write clears it.
//   - Text writes: every string anywhere in a write body (keys too, any depth)
//     and any GraphQL document containing the word "mutation" is scanned first.
//     A finding, a missing scanner or a scan error refuses the write
//     (SecretRefused) and nothing is sent.
//   - Budget: requests per rolling hour are counted; a request past the
//     ceiling, or sent while the last x-ratelimit-remaining is below the
//     floor, is refused with a BudgetError before it is sent. The error says
//     when the budget frees up (RetryAfter); the client never retries it
//     itself. A request sent under WithCount is also added to that Count.
//   - Tokens and keys are never printed, logged or put in an error.
//
// SecretRefused is non-retryable. A BudgetError clears by itself, so a caller
// running under a retrying scheduler should retry it after RetryAfter, not at
// its ordinary backoff.
package ghclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	defaultBaseURL = "https://api.github.com"
	secondaryWait  = 60 * time.Second
	maxBody        = 32 << 20
)

// GitHubError is a 4xx/5xx (or GraphQL errors) answer.
type GitHubError struct {
	Status  int
	Message string
}

func (e *GitHubError) Error() string { return fmt.Sprintf("GitHub %d: %s", e.Status, e.Message) }

// RateLimited means a rate limit would need a wait past the cap or the tries ran out.
type RateLimited struct{ GitHubError }

// SecretRefused means the text-write gate refused; nothing was sent.
type SecretRefused struct{ Reason string }

func (e *SecretRefused) Error() string { return "write refused: " + e.Reason }

// BudgetError means the request budget refused the request; nothing was sent.
type BudgetError struct {
	Reason     string
	RetryAfter time.Duration // when the budget frees up: the oldest request leaves the hour, or the quota resets
}

func (e *BudgetError) Error() string { return "request budget: " + e.Reason }

// ErrStop returned from a Paginate callback ends the iteration without error.
var ErrStop = errors.New("stop pagination")

// Options configures a Client. Zero values take the defaults noted.
type Options struct {
	BaseURL        string // default https://api.github.com
	AppID          string // GitHub App id (with InstallationID and KeyFile)
	InstallationID string
	KeyFile        string // path of the app's PEM private key
	KeyPEM         []byte // the key itself, held in memory only (read from 1Password Connect at startup)
	Repo           string // owner/name: finds the installation when InstallationID is empty
	StaticToken    string // tests only: used instead of the App auth

	Timeout  time.Duration // per request, including the body read; default 30s
	MaxTries int           // default 4
	MaxWait  time.Duration // default 5m
	MemoTTL  time.Duration // default 10s

	// Ceiling is requests per rolling hour. The default is 2400: one App installation has 5000 an hour on
	// GitHub's side, the edge and the worker are separate processes with a ceiling each, and Floor guards the
	// real quota, so two processes at the ceiling stay under it.
	Ceiling int
	Floor   int // refuse when the last x-ratelimit-remaining is below this; default 1000

	Scanner Scanner                                          // default: the fixed gitleaks scanner
	Sleep   func(ctx context.Context, d time.Duration) error // default: a context-aware sleep
	Now     func() time.Time                                 // default time.Now
	HTTP    *http.Client                                     // default: a plain client
}

type tokenSource interface {
	Token(ctx context.Context) (string, error)
	// Invalidate drops a cached token; it reports whether a retry can help.
	Invalidate() bool
}

type memoEntry struct {
	raw  []byte
	link string
	at   time.Time
}

// Client talks to the GitHub API. It is safe for concurrent use.
type Client struct {
	base    *url.URL
	opt     Options
	auth    tokenSource
	httpc   *http.Client
	scanner Scanner
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error

	mu        sync.Mutex
	memo      map[string]memoEntry
	sent      []time.Time // request times within the last hour
	remaining int         // last x-ratelimit-remaining, -1 unknown
	resetAt   time.Time   // last x-ratelimit-reset
}

// New builds a Client.
func New(o Options) (*Client, error) {
	if o.BaseURL == "" {
		o.BaseURL = defaultBaseURL
	}
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.MaxTries == 0 {
		o.MaxTries = 4
	}
	if o.MaxWait == 0 {
		o.MaxWait = 5 * time.Minute
	}
	if o.MemoTTL == 0 {
		o.MemoTTL = 10 * time.Second
	}
	if o.Ceiling == 0 {
		o.Ceiling = 2400
	}
	if o.Floor == 0 {
		o.Floor = 1000
	}
	base, err := url.Parse(o.BaseURL)
	if err != nil || base.Host == "" {
		return nil, errors.New("ghclient: invalid BaseURL")
	}
	c := &Client{base: base, opt: o, httpc: o.HTTP, scanner: o.Scanner, now: o.Now, sleep: o.Sleep,
		memo: map[string]memoEntry{}, remaining: -1}
	if c.httpc == nil {
		c.httpc = &http.Client{}
	}
	if c.scanner == nil {
		c.scanner = gitleaksScanner{}
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.sleep == nil {
		c.sleep = sleepCtx
	}
	switch {
	case o.StaticToken != "":
		c.auth = staticToken(o.StaticToken)
	case o.AppID != "" && (o.InstallationID != "" || o.Repo != "") && (o.KeyFile != "" || len(o.KeyPEM) > 0):
		c.auth = &AppAuth{client: c}
	default:
		return nil, errors.New("ghclient: need StaticToken or AppID, an InstallationID (or Repo) and a key (KeyFile or KeyPEM)")
	}
	return c, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }
func (s staticToken) Invalidate() bool                      { return false }

// Budget reports requests sent in the last hour, the ceiling, and the last
// x-ratelimit-remaining seen (-1 when none yet).
func (c *Client) Budget() (used, ceiling, remaining int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	return len(c.sent), c.opt.Ceiling, c.remaining
}

func (c *Client) prune() {
	cut := c.now().Add(-time.Hour)
	i := 0
	for i < len(c.sent) && c.sent[i].Before(cut) {
		i++
	}
	c.sent = c.sent[i:]
}

// reserve counts one request, or refuses it.
func (c *Client) reserve() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune()
	if len(c.sent) >= c.opt.Ceiling {
		return &BudgetError{fmt.Sprintf("%d requests in the last hour reached the ceiling of %d", len(c.sent), c.opt.Ceiling),
			max(time.Second, c.sent[0].Add(time.Hour).Sub(c.now()))}
	}
	if c.remaining >= 0 && c.remaining < c.opt.Floor && c.now().Before(c.resetAt) {
		return &BudgetError{fmt.Sprintf("x-ratelimit-remaining %d is below the floor of %d", c.remaining, c.opt.Floor),
			max(time.Second, c.resetAt.Sub(c.now()))}
	}
	c.sent = append(c.sent, c.now())
	return nil
}

// send is one HTTP exchange, counted against the budget.
func (c *Client) send(ctx context.Context, method, path string, payload []byte) (int, http.Header, []byte, error) {
	if err := c.reserve(); err != nil {
		return 0, nil, nil, err
	}
	countOf(ctx)
	tok, err := c.auth.Token(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.opt.Timeout)
	defer cancel()
	status, hdr, body, err := c.exchange(ctx, method, c.base.Scheme+"://"+c.base.Host+path, tok, payload)
	if err != nil {
		return 0, nil, nil, err
	}
	c.mu.Lock()
	if v, err := strconv.Atoi(hdr.Get("X-Ratelimit-Remaining")); err == nil {
		c.remaining = v
		if r, err := strconv.ParseInt(hdr.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			c.resetAt = time.Unix(r, 0)
		}
	}
	c.mu.Unlock()
	return status, hdr, body, nil
}

func (c *Client) exchange(ctx context.Context, method, u, bearer string, payload []byte) (int, http.Header, []byte, error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, nil, errors.New("ghclient: bad request")
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "tbhb-loop-worker")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		// url.Error carries the URL, never the headers; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, nil, nil, fmt.Errorf("%s %s: %w", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s %s: reading response: %w", method, req.URL.Path, err)
	}
	return resp.StatusCode, resp.Header, body, nil
}

func message(body []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &m) == nil && m.Message != "" {
		return m.Message
	}
	if len(body) > 200 {
		body = body[:200]
	}
	return string(body)
}

var rateWords = regexp.MustCompile(`(?i)rate limit|abuse`)

// waitFor is the wait before resending, or 0 when this is not a rate limit.
func (c *Client) waitFor(status int, h http.Header, body []byte, tries int) time.Duration {
	if status != 403 && status != 429 {
		return 0
	}
	if v, err := strconv.ParseFloat(h.Get("Retry-After"), 64); err == nil {
		return max(time.Second, time.Duration(v*float64(time.Second)))
	}
	if h.Get("X-Ratelimit-Remaining") == "0" {
		if r, err := strconv.ParseInt(h.Get("X-Ratelimit-Reset"), 10, 64); err == nil {
			return max(time.Second, time.Unix(r, 0).Sub(c.now())+time.Second)
		}
	}
	if status == 429 || rateWords.MatchString(message(body)) {
		return secondaryWait << tries
	}
	return 0
}

// call sends a request, waiting out rate limits; it returns the body of a 2xx/3xx answer.
func (c *Client) call(ctx context.Context, method, path string, payload []byte) (http.Header, []byte, error) {
	refreshed := false
	for tries := 0; ; {
		status, hdr, body, err := c.send(ctx, method, path, payload)
		if err != nil {
			return nil, nil, err
		}
		if status == 401 && !refreshed && c.auth.Invalidate() {
			refreshed = true
			continue
		}
		wait := c.waitFor(status, hdr, body, tries)
		if wait == 0 {
			if status >= 400 {
				m := message(body)
				if len(m) > 300 {
					m = m[:300]
				}
				return nil, nil, &GitHubError{status, m}
			}
			return hdr, body, nil
		}
		tries++
		if wait > c.opt.MaxWait || tries >= c.opt.MaxTries {
			return nil, nil, &RateLimited{GitHubError{status, fmt.Sprintf("rate limited; would wait %ds", int(wait.Seconds()))}}
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, nil, err
		}
	}
}

// get is a memoised GET (unless fresh): the body and the Link header.
func (c *Client) get(ctx context.Context, path string, fresh bool) ([]byte, string, error) {
	if !fresh {
		c.mu.Lock()
		e, ok := c.memo[path]
		c.mu.Unlock()
		if ok && c.now().Sub(e.at) < c.opt.MemoTTL {
			return append([]byte(nil), e.raw...), e.link, nil
		}
	}
	hdr, body, err := c.call(ctx, "GET", path, nil)
	if err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	c.memo[path] = memoEntry{append([]byte(nil), body...), hdr.Get("Link"), c.now()}
	c.mu.Unlock()
	return body, hdr.Get("Link"), nil
}

// write scans the body, clears the memo, and sends it. A refusal sends nothing and keeps the memo.
func (c *Client) write(ctx context.Context, method, path string, body any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
		if err := c.gate(ctx, payload); err != nil {
			return nil, err
		}
	}
	c.clearMemo()
	_, raw, err := c.call(ctx, method, path, payload)
	return raw, err
}

func (c *Client) clearMemo() {
	c.mu.Lock()
	c.memo = map[string]memoEntry{}
	c.mu.Unlock()
}

func decode(raw []byte) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var v any
	err := json.Unmarshal(raw, &v)
	return v, err
}

// REST makes one request and returns the decoded JSON of the answer.
func (c *Client) REST(ctx context.Context, method, path string, body any) (any, error) {
	if method == "GET" {
		raw, _, err := c.get(ctx, path, false)
		if err != nil {
			return nil, err
		}
		return decode(raw)
	}
	raw, err := c.write(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	return decode(raw)
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// Paginate calls fn for each item of a list GET, one page per request, and
// fetches the next page only after fn has seen the whole current one. fn
// returning ErrStop ends it quietly. A page that is a JSON object (check-runs
// style) yields the items of its one array field.
func (c *Client) Paginate(ctx context.Context, path string, fn func(item json.RawMessage) error) error {
	for path != "" {
		raw, link, err := c.get(ctx, path, false)
		if err != nil {
			return err
		}
		items, err := pageItems(raw)
		if err != nil {
			return err
		}
		for _, it := range items {
			if err := fn(it); err != nil {
				if errors.Is(err, ErrStop) {
					return nil
				}
				return err
			}
		}
		path = c.nextPath(link)
	}
	return nil
}

func pageItems(raw []byte) ([]json.RawMessage, error) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		return list, nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) == nil {
		for _, v := range obj {
			if json.Unmarshal(v, &list) == nil && len(v) > 0 && v[0] == '[' {
				return list, nil
			}
		}
	}
	return nil, errors.New("ghclient: paginate: response is not a list")
}

// nextPath is the path of the rel=next link, "" when none or when it names another host.
func (c *Client) nextPath(link string) string {
	m := nextLink.FindStringSubmatch(link)
	if m == nil {
		return ""
	}
	u, err := url.Parse(m[1])
	if err != nil || (u.Host != "" && (u.Host != c.base.Host || u.Scheme != c.base.Scheme)) {
		return ""
	}
	return u.RequestURI()
}

// GraphQL runs a document and returns the decoded `data`. A document that
// contains the word "mutation" anywhere is scanned first and clears the memo.
func (c *Client) GraphQL(ctx context.Context, query string, vars map[string]any) (any, error) {
	raw, err := c.graphql(ctx, query, vars)
	if err != nil {
		return nil, err
	}
	return decode(raw)
}

// graphql returns the raw `data` object.
func (c *Client) graphql(ctx context.Context, query string, vars map[string]any) (json.RawMessage, error) {
	if vars == nil {
		vars = map[string]any{}
	}
	payload, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, err
	}
	if mutationRe.MatchString(query) {
		if err := c.gate(ctx, payload); err != nil {
			return nil, err
		}
		c.clearMemo()
	}
	_, raw, err := c.call(ctx, "POST", "/graphql", payload)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("ghclient: bad GraphQL response")
	}
	if len(out.Errors) > 0 {
		m := out.Errors[0].Message
		if len(m) > 300 {
			m = m[:300]
		}
		return nil, &GitHubError{200, m}
	}
	return out.Data, nil
}
