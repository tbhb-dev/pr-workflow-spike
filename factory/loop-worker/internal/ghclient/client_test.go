// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeScanner struct {
	err   error
	texts []string
}

func (f *fakeScanner) Scan(_ context.Context, t string) error {
	f.texts = append(f.texts, t)
	return f.err
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type fixture struct {
	srv    *httptest.Server
	c      *Client
	clk    *clock
	sleeps []time.Duration
	scan   *fakeScanner
	mu     sync.Mutex
	hits   []string
}

func newFixture(t *testing.T, h http.HandlerFunc, mod func(*Options)) *fixture {
	t.Helper()
	f := &fixture{clk: &clock{time.Unix(1_800_000_000, 0)}, scan: &fakeScanner{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits = append(f.hits, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	o := Options{BaseURL: f.srv.URL, StaticToken: "tok", Scanner: f.scan, Now: f.clk.now,
		Sleep: func(_ context.Context, d time.Duration) error {
			f.sleeps = append(f.sleeps, d)
			f.clk.t = f.clk.t.Add(d)
			return nil
		}}
	if mod != nil {
		mod(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	f.c = c
	return f
}

func (f *fixture) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.hits) }

func TestPaginateStopsEarlyAndStaysOnHost(t *testing.T) {
	tests := []struct {
		name     string
		stopAt   int // stop after this many items; 0 = never
		next     func(srv string, page int) string
		wantHits int
		wantItem int
	}{
		{"stops early, one request", 1, func(s string, p int) string { return fmt.Sprintf(`<%s/l?page=%d>; rel="next"`, s, p+1) }, 1, 1},
		{"walks every page", 0, func(s string, p int) string {
			if p < 3 {
				return fmt.Sprintf(`<%s/l?page=%d>; rel="next"`, s, p+1)
			}
			return ""
		}, 3, 3},
		{"never another host", 0, func(string, int) string { return `<https://evil.example/l?page=2>; rel="next"` }, 1, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				p := 1
				fmt.Sscanf(r.URL.Query().Get("page"), "%d", &p)
				if l := tc.next(f.srv.URL, p); l != "" {
					w.Header().Set("Link", l)
				}
				fmt.Fprintf(w, `[{"n":%d}]`, p)
			}, nil)
			items := 0
			err := f.c.Paginate(context.Background(), "/l", func(json.RawMessage) error {
				items++
				if tc.stopAt > 0 && items >= tc.stopAt {
					return ErrStop
				}
				return nil
			})
			if err != nil || f.count() != tc.wantHits || items != tc.wantItem {
				t.Fatalf("err=%v hits=%d items=%d, want hits=%d items=%d", err, f.count(), items, tc.wantHits, tc.wantItem)
			}
		})
	}
}

func TestRateLimitWaits(t *testing.T) {
	reset := func(f *fixture) string { return fmt.Sprint(f.clk.t.Add(30 * time.Second).Unix()) }
	tests := []struct {
		name       string
		header     func(f *fixture, w http.Header)
		status     int
		msg        string
		failures   int // answers that fail before a success; -1 always
		maxWait    time.Duration
		wantSleeps []time.Duration
		wantErr    bool
	}{
		{"retry-after", func(_ *fixture, h http.Header) { h.Set("Retry-After", "7") }, 403, "x", 1, 0, []time.Duration{7 * time.Second}, false},
		{"reset header", func(f *fixture, h http.Header) {
			h.Set("X-Ratelimit-Remaining", "0")
			h.Set("X-Ratelimit-Reset", reset(f))
		}, 403, "x", 1, 0, []time.Duration{31 * time.Second}, false},
		{"secondary doubles", func(*fixture, http.Header) {}, 403, "You have exceeded a secondary rate limit", 2, 0, []time.Duration{60 * time.Second, 120 * time.Second}, false},
		{"over the cap", func(_ *fixture, h http.Header) { h.Set("Retry-After", "900") }, 429, "x", 1, 0, nil, true},
		{"tries bounded", func(_ *fixture, h http.Header) { h.Set("Retry-After", "1") }, 429, "x", -1, 0, []time.Duration{time.Second, time.Second, time.Second}, true},
		{"plain 403 is not a limit", func(*fixture, http.Header) {}, 403, "Resource not accessible", -1, 0, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			n := 0
			f = newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				n++
				if tc.failures < 0 || n <= tc.failures {
					tc.header(f, w.Header())
					w.WriteHeader(tc.status)
					fmt.Fprintf(w, `{"message":%q}`, tc.msg)
					return
				}
				fmt.Fprint(w, `{"ok":true}`)
			}, func(o *Options) { o.Floor = 1 }) // floor off: these tests are about waits
			_, err := f.c.REST(context.Background(), "GET", "/x", nil)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if fmt.Sprint(f.sleeps) != fmt.Sprint(tc.wantSleeps) {
				t.Fatalf("sleeps=%v want %v", f.sleeps, tc.wantSleeps)
			}
			if tc.name == "over the cap" {
				var rl *RateLimited
				if !errors.As(err, &rl) {
					t.Fatalf("want RateLimited, got %T", err)
				}
			}
		})
	}
}

func TestMemoClearedByWrite(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"a":1}`) }, nil)
	ctx := context.Background()
	steps := []struct {
		method, path string
		wantHits     int
	}{
		{"GET", "/m", 1}, {"GET", "/m", 1}, // memo hit
		{"GET", "/other", 2},
		{"POST", "/w", 3}, // write clears
		{"GET", "/m", 4}, {"GET", "/m", 4},
	}
	for i, s := range steps {
		var body any
		if s.method != "GET" {
			body = map[string]string{"k": "v"}
		}
		if _, err := f.c.REST(ctx, s.method, s.path, body); err != nil {
			t.Fatal(err)
		}
		if f.count() != s.wantHits {
			t.Fatalf("step %d: hits=%d want %d", i, f.count(), s.wantHits)
		}
	}
	f.clk.t = f.clk.t.Add(time.Minute) // past the TTL
	f.c.REST(ctx, "GET", "/m", nil)
	if f.count() != 5 {
		t.Fatalf("memo should expire, hits=%d", f.count())
	}
}

func TestSecretGate(t *testing.T) {
	tests := []struct {
		name    string
		scanErr error
		call    func(c *Client) error
		wantErr bool
		scanned string // substring that must have been scanned
	}{
		{"clean body", nil, func(c *Client) error {
			_, err := c.REST(context.Background(), "POST", "/w", map[string]any{"a": []any{map[string]any{"deep": "VALUE"}}})
			return err
		}, false, "VALUE"},
		{"finding in nested value", errors.New("finding"), func(c *Client) error {
			_, err := c.REST(context.Background(), "POST", "/w", map[string]any{"a": []any{map[string]any{"deep": "x"}}})
			return err
		}, true, "x"},
		{"key is scanned", errors.New("finding"), func(c *Client) error {
			_, err := c.REST(context.Background(), "PATCH", "/w", map[string]any{"SECRETKEY": 1})
			return err
		}, true, "SECRETKEY"},
		{"scanner missing", errors.New("gitleaks did not run cleanly"), func(c *Client) error {
			_, err := c.REST(context.Background(), "PUT", "/w", map[string]any{"a": "b"})
			return err
		}, true, "b"},
		{"graphql mutation in comment", errors.New("finding"), func(c *Client) error {
			_, err := c.GraphQL(context.Background(), "# MUTATION\nquery { viewer { login } }", nil)
			return err
		}, true, "viewer"},
		{"graphql query not scanned", errors.New("finding"), func(c *Client) error {
			_, err := c.GraphQL(context.Background(), "query { viewer { login } }", nil)
			return err
		}, false, ""},
		{"comment helper", errors.New("finding"), func(c *Client) error {
			_, err := c.CreateIssueComment(context.Background(), "o/r", 1, "text")
			return err
		}, true, "text"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":{},"id":1}`) }, nil)
			f.scan.err = tc.scanErr
			err := tc.call(f.c)
			var sr *SecretRefused
			if tc.wantErr {
				if !errors.As(err, &sr) {
					t.Fatalf("want SecretRefused, got %v", err)
				}
				if f.count() != 0 {
					t.Fatalf("sent %d requests despite refusal", f.count())
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.scanned != "" && !strings.Contains(strings.Join(f.scan.texts, "|"), tc.scanned) {
				t.Fatalf("scanned %q, missing %q", f.scan.texts, tc.scanned)
			}
			if !tc.wantErr && tc.scanned == "" && len(f.scan.texts) != 0 {
				t.Fatalf("unexpected scan %q", f.scan.texts)
			}
		})
	}
}

func TestGitleaksScannerFailsClosed(t *testing.T) {
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tests := []struct {
		name, bin string
		wantErr   string
	}{
		{"clean", script("ok", `[ "$1 $2 $3 $4 $5" = "stdin --no-banner --redact --exit-code 1" ] && cat >/dev/null`), ""},
		{"finding", script("find", "exit 1"), "finding"},
		{"crash", script("crash", "exit 2"), "did not run"},
		{"missing", filepath.Join(dir, "nope"), "did not run"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPIKE_GITLEAKS", tc.bin)
			err := gitleaksScanner{}.Scan(context.Background(), "text")
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err=%v want %q", err, tc.wantErr)
			}
		})
	}
}

func TestBudget(t *testing.T) {
	tests := []struct {
		name      string
		ceiling   int
		remaining string // x-ratelimit-remaining the server sends ("" none)
		calls     int
		wantHits  int
		wantErr   bool
	}{
		{"under ceiling", 3, "", 3, 3, false},
		{"past ceiling is refused unsent", 2, "", 3, 2, true},
		{"low remaining refuses next", 100, "999", 2, 1, true},
		{"remaining at floor passes", 100, "1000", 2, 2, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			f = newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.remaining != "" {
					w.Header().Set("X-Ratelimit-Remaining", tc.remaining)
					w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(f.clk.t.Add(time.Hour).Unix()))
				}
				fmt.Fprint(w, `{}`)
			}, func(o *Options) { o.Ceiling = tc.ceiling })
			var err error
			for i := 0; i < tc.calls; i++ {
				_, err = f.c.REST(context.Background(), "GET", fmt.Sprintf("/p%d", i), nil)
			}
			var be *BudgetError
			if tc.wantErr != errors.As(err, &be) || f.count() != tc.wantHits {
				t.Fatalf("err=%v hits=%d, want err=%v hits=%d", err, f.count(), tc.wantErr, tc.wantHits)
			}
			used, ceil, rem := f.c.Budget()
			if used != tc.wantHits || ceil != tc.ceiling {
				t.Fatalf("Budget() = %d,%d,%d", used, ceil, rem)
			}
		})
	}
	t.Run("rolling hour frees the budget", func(t *testing.T) {
		f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }, func(o *Options) { o.Ceiling = 1 })
		f.c.REST(context.Background(), "GET", "/a", nil)
		if _, err := f.c.REST(context.Background(), "GET", "/b", nil); err == nil {
			t.Fatal("want refusal")
		}
		f.clk.t = f.clk.t.Add(61 * time.Minute)
		if _, err := f.c.REST(context.Background(), "GET", "/b", nil); err != nil {
			t.Fatal(err)
		}
	})
}

func genKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "app.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})
	if err := os.WriteFile(p, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return k, p
}

func TestJWTShape(t *testing.T) {
	key, _ := genKey(t)
	now := time.Unix(1_800_000_000, 0)
	jwt, err := signJWT(key, "12345", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("parts=%d", len(parts))
	}
	dec := func(s string, v any) {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil || json.Unmarshal(b, v) != nil {
			t.Fatalf("decode %q: %v", s, err)
		}
	}
	var head map[string]string
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	dec(parts[0], &head)
	dec(parts[1], &claims)
	if head["alg"] != "RS256" || head["typ"] != "JWT" {
		t.Fatalf("header %v", head)
	}
	if claims.Iss != "12345" || claims.Iat != now.Unix()-60 || claims.Exp != now.Unix()+540 {
		t.Fatalf("claims %+v", claims)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature: %v", err)
	}
}

func TestAppTokenCacheAndRefresh(t *testing.T) {
	key, keyFile := genKey(t)
	var mu sync.Mutex
	mints := 0
	var apiAuth []string
	var clk *clock
	revoked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/app/installations/77/access_tokens" {
			mints++
			// the bearer must be a JWT signed by our key
			p := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
			sig, _ := base64.RawURLEncoding.DecodeString(p[len(p)-1])
			sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
			if len(p) != 3 || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig) != nil {
				w.WriteHeader(401)
				return
			}
			w.WriteHeader(201)
			fmt.Fprintf(w, `{"token":"inst-%d","expires_at":%q}`, mints, clk.t.Add(time.Hour).UTC().Format(time.RFC3339))
			return
		}
		apiAuth = append(apiAuth, r.Header.Get("Authorization"))
		if revoked == "*" || r.Header.Get("Authorization") == "Bearer "+revoked {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	clk = &clock{time.Unix(1_800_000_000, 0)}
	c, err := New(Options{BaseURL: srv.URL, AppID: "9", InstallationID: "77", KeyFile: keyFile, Now: clk.now, Scanner: &fakeScanner{}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(p string) error { _, err := c.REST(context.Background(), "GET", p, nil); return err }
	steps := []struct {
		name      string
		do        func() error
		wantMints int
		wantAuth  string
	}{
		{"first call mints", func() error { return get("/a") }, 1, "Bearer inst-1"},
		{"cached", func() error { return get("/b") }, 1, "Bearer inst-1"},
		{"refresh 5m before expiry", func() error { clk.t = clk.t.Add(56 * time.Minute); return get("/c") }, 2, "Bearer inst-2"},
		{"401 refreshes once", func() error { revoked = "inst-2"; return get("/d") }, 3, "Bearer inst-3"},
	}
	for _, s := range steps {
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		mu.Lock()
		got := apiAuth[len(apiAuth)-1]
		m := mints
		mu.Unlock()
		if m != s.wantMints || got != s.wantAuth {
			t.Fatalf("%s: mints=%d auth=%q, want %d %q", s.name, m, got, s.wantMints, s.wantAuth)
		}
	}
	// a persistent 401 is an error, not a loop, and names no token
	revoked = "*"
	before := mints
	err = get("/e")
	if mints != before+1 {
		t.Fatalf("persistent 401 should mint once more, minted %d", mints-before)
	}
	if err == nil || strings.Contains(err.Error(), "inst-") {
		t.Fatalf("want a 401 error without the token, got %v", err)
	}
}

func TestEnqueuePRHeadCheck(t *testing.T) {
	tests := []struct {
		name       string
		expect     string
		wantErr    bool
		wantMutate bool
	}{
		{"head matches", "aaa111", false, true},
		{"head moved", "bbb222", true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mutations int
			var vars map[string]any
			f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/graphql" {
					var in struct {
						Query     string
						Variables map[string]any
					}
					json.NewDecoder(r.Body).Decode(&in)
					if strings.Contains(in.Query, "enqueuePullRequest") {
						mutations++
						vars = in.Variables
					}
					fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"E1","position":2,"state":"QUEUED"}}}}`)
					return
				}
				fmt.Fprint(w, `{"number":5,"node_id":"PR_node","head":{"sha":"aaa111","ref":"h"},"base":{"sha":"c","ref":"main"}}`)
			}, nil)
			e, err := f.c.EnqueuePR(context.Background(), "o/r", 5, tc.expect)
			if (err != nil) != tc.wantErr || (mutations == 1) != tc.wantMutate {
				t.Fatalf("err=%v mutations=%d", err, mutations)
			}
			if tc.wantMutate && (e == nil || e.Position != 2 || vars["id"] != "PR_node" || vars["head"] != "aaa111") {
				t.Fatalf("entry=%+v vars=%v", e, vars)
			}
			if tc.wantMutate && len(f.scan.texts) != 1 {
				t.Fatalf("mutation not scanned: %v", f.scan.texts)
			}
		})
	}
}

func TestEnqueueHeadCheckBypassesMemo(t *testing.T) {
	head := "aaa111"
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":null}}}`)
			return
		}
		fmt.Fprintf(w, `{"node_id":"n","head":{"sha":%q}}`, head)
	}, nil)
	ctx := context.Background()
	if _, err := f.c.restPR(ctx, "o/r", 1, false); err != nil { // warms the memo
		t.Fatal(err)
	}
	head = "ccc333"
	if _, err := f.c.EnqueuePR(ctx, "o/r", 1, "aaa111"); err == nil {
		t.Fatal("stale memo let a moved head through")
	}
}

func TestGetPRAndChecks(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/graphql":
			fmt.Fprint(w, `{"data":{"repository":{"pullRequest":{"reviewDecision":"APPROVED","autoMergeRequest":{"enabledAt":"x"},"mergeQueueEntry":null}}}}`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprint(w, `{"total_count":2,"check_runs":[{"name":"a","status":"completed","conclusion":"success"},{"name":"b","status":"in_progress","conclusion":null}]}`)
		default:
			fmt.Fprint(w, `{"number":3,"state":"open","draft":true,"mergeable":null,"mergeable_state":"unknown","title":"T","labels":[{"name":"x"}],"head":{"sha":"h","ref":"hr"},"base":{"sha":"b","ref":"main"}}`)
		}
	}, nil)
	p, err := f.c.GetPR(context.Background(), "o/r", 3)
	if err != nil || p.Number != 3 || !p.Draft || p.Mergeable != nil || p.ReviewDecision != "APPROVED" || !p.AutoMergeEnabled ||
		p.MergeQueueEntry != nil || p.HeadSHA != "h" || p.BaseRef != "main" || len(p.Labels) != 1 {
		t.Fatalf("pr=%+v err=%v", p, err)
	}
	ch, err := f.c.ChecksForSHA(context.Background(), "o/r", "h")
	if err != nil || ch.Conclusion != "pending" || len(ch.Runs) != 2 {
		t.Fatalf("checks=%+v err=%v", ch, err)
	}
	if _, err := f.c.GetPR(context.Background(), "bad repo", 1); err == nil {
		t.Fatal("bad repo accepted")
	}
}

// A refusal says when the budget frees up, and a Count under the context sees only the requests sent.
func TestBudgetRetryAfterAndCount(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }, func(o *Options) { o.Ceiling = 2 })
	ctx, n := WithCount(context.Background())
	f.c.REST(ctx, "GET", "/a", nil)
	f.clk.t = f.clk.t.Add(20 * time.Minute)
	f.c.REST(ctx, "GET", "/b", nil)
	_, err := f.c.REST(ctx, "GET", "/c", nil)
	var be *BudgetError
	if !errors.As(err, &be) {
		t.Fatalf("want a budget refusal, got %v", err)
	}
	if be.RetryAfter != 40*time.Minute {
		t.Fatalf("RetryAfter = %v, want 40m (the first request leaves the hour then)", be.RetryAfter)
	}
	if n.N() != 2 {
		t.Fatalf("count = %d, want 2 (the refused request is not sent)", n.N())
	}
	if _, other := WithCount(context.Background()); other.N() != 0 {
		t.Fatal("a fresh count starts at 0")
	}
}

func TestDefaultCeilingIsRaised(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }, nil)
	if _, ceil, _ := f.c.Budget(); ceil != 2400 {
		t.Fatalf("default ceiling = %d, want 2400", ceil)
	}
}
