// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package runid is the identity of one agent run: who is calling the agent API.
//
// The ID is a SPIFFE ID, spiffe://tbhb.dev/<host>/run/<run-id>, because production will probably issue
// SPIFFE credentials. The service parses the ID and authorizes on it; the per-run bearer stands in for the
// X.509-SVID that would prove the caller holds that ID. Swapping the credential changes how Resolve proves
// possession, not the model: an ID bound to a workflow, step, PR and attempt, valid while the run lives.
// This is not hardened authentication: the bearer only maps a call to one run.
package runid

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TrustDomain is the one trust domain every ID sits under.
const TrustDomain = "tbhb.dev"

var segRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Format builds the SPIFFE ID of a run. Host and run id must be single plain path segments.
func Format(host, run string) (string, error) {
	if !segRE.MatchString(host) || !segRE.MatchString(run) {
		return "", fmt.Errorf("host %q or run id %q is not a plain path segment", host, run)
	}
	return "spiffe://" + TrustDomain + "/" + host + "/run/" + run, nil
}

// Parse splits a SPIFFE ID into host and run id. It accepts only spiffe://tbhb.dev/<host>/run/<run-id>:
// no port, userinfo, query, fragment, empty or dot segments, or further path.
func Parse(id string) (host, run string, err error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "spiffe" || u.Host != TrustDomain || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.Contains(id, "#") || strings.Contains(id, "?") {
		return "", "", errors.New("not a spiffe://" + TrustDomain + " ID")
	}
	p := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
	if len(p) != 3 || p[1] != "run" || !segRE.MatchString(p[0]) || !segRE.MatchString(p[2]) {
		return "", "", errors.New("the path must be /<host>/run/<run-id>")
	}
	return p[0], p[2], nil
}

// Record is what the launcher binds a run's ID to. Only the bearer's hash is kept.
type Record struct {
	ID          string    `json:"id"`           // the SPIFFE ID
	RunID       string    `json:"run_id"`       // the run's launch name
	Host        string    `json:"host"`         // the host segment of the ID
	RunKey      string    `json:"run_key"`      // the workflow's key for this run
	Workflow    string    `json:"workflow"`     // the PR workflow the run reports to; empty when the run has no PR yet
	RunWorkflow string    `json:"run_workflow"` // the run's own child workflow
	Step        string    `json:"step"`         // build, fix, fix-conflict, base, review
	PR          int       `json:"pr"`           // 0 for a build run
	Attempt     int       `json:"attempt"`
	TokenSHA    string    `json:"token_sha256"`
	Created     time.Time `json:"created"`
	Ended       time.Time `json:"ended,omitempty"` // zero while the run lives
}

// Binding is the part of a Record the workflow's key determines.
type Binding struct {
	Step, Workflow, RunWorkflow string
	PR, Attempt                 int
}

// ParseKey reads a run key, "<owner>/<repo>/<pr>/<step>/<n>[-<epoch>]" for a PR run or
// "<owner>/<repo>/issue-<n>/build/<n>" for a build run, into its step, PR and attempt.
func ParseKey(key string) (step string, pr, attempt int, err error) {
	p := strings.Split(key, "/")
	if len(p) != 5 {
		return "", 0, 0, fmt.Errorf("run key %q has an unknown shape", key)
	}
	if attempt, err = strconv.Atoi(strings.SplitN(p[4], "-", 2)[0]); err != nil {
		return "", 0, 0, fmt.Errorf("run key %q has no attempt", key)
	}
	step = p[3]
	if !strings.HasPrefix(p[2], "issue-") {
		if pr, err = strconv.Atoi(p[2]); err != nil || pr <= 0 {
			return "", 0, 0, fmt.Errorf("run key %q has no pull request", key)
		}
	}
	return step, pr, attempt, nil
}

// BindingFor derives a run's binding from its key. The workflow IDs repeat workflows.PRID and
// workflows.RunID ("pr/<owner>/<repo>/<n>", "run/<key>"), which this package cannot import; a test pins them.
func BindingFor(key string) (Binding, error) {
	step, pr, attempt, err := ParseKey(key)
	if err != nil {
		return Binding{}, err
	}
	b := Binding{Step: step, PR: pr, Attempt: attempt, RunWorkflow: "run/" + key}
	if pr > 0 {
		p := strings.Split(key, "/")
		b.Workflow = fmt.Sprintf("pr/%s/%s/%d", p[0], p[1], pr)
	}
	return b, nil
}

// Registry keeps the records under <dir>/<run-id>.json. The launcher and the API service are separate
// processes, so the files are the shared state. A run is also ended once its exit file exists under RunsDir.
type Registry struct {
	Dir     string // identities
	RunsDir string // <state>/runs; <run-id>/exit marks a run that has finished
	Now     func() time.Time
}

func (r *Registry) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Registry) path(run string) string { return filepath.Join(r.Dir, run+".json") }

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// Mint records the identity of run on host and returns the record and the bearer to hand the run. The
// bearer is 32 random bytes; minting the same run again replaces the old bearer.
func (r *Registry) Mint(host, run, runKey string, b Binding) (Record, string, error) {
	id, err := Format(host, run)
	if err != nil {
		return Record{}, "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Record{}, "", err
	}
	tok := hex.EncodeToString(raw)
	rec := Record{ID: id, RunID: run, Host: host, RunKey: runKey, Workflow: b.Workflow, RunWorkflow: b.RunWorkflow,
		Step: b.Step, PR: b.PR, Attempt: b.Attempt, TokenSHA: hashToken(tok), Created: r.now().UTC()}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return Record{}, "", err
	}
	data, _ := json.Marshal(rec)
	tmp := r.path(run) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return Record{}, "", err
	}
	return rec, tok, os.Rename(tmp, r.path(run))
}

func (r *Registry) load(run string) (Record, error) {
	var rec Record
	b, err := os.ReadFile(r.path(run))
	if err != nil {
		return rec, err
	}
	return rec, json.Unmarshal(b, &rec)
}

// End marks the run as ended; its bearer stops working. Ending an unknown or ended run is a no-op.
func (r *Registry) End(run string) error {
	rec, err := r.load(run)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !rec.Ended.IsZero() {
		return nil
	}
	rec.Ended = r.now().UTC()
	data, _ := json.Marshal(rec)
	tmp := r.path(run) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path(run))
}

// Errors Resolve returns; the API maps them to statuses and messages.
var (
	ErrUnauthenticated = errors.New("unknown run identity or wrong bearer")
	ErrEnded           = errors.New("the run has ended")
)

// Resolve authenticates a call: the claimed SPIFFE ID must parse, name a minted run, and the bearer must be
// that run's. It returns the run's record, or ErrEnded (with the record) when the run is over. Unknown IDs and
// wrong bearers are indistinguishable, so a caller learns nothing about which runs exist.
func (r *Registry) Resolve(claimedID, bearer string) (Record, error) {
	host, run, err := Parse(claimedID)
	if err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrUnauthenticated, err)
	}
	rec, err := r.load(run)
	if err != nil || rec.ID != claimedID || rec.Host != host {
		return Record{}, ErrUnauthenticated
	}
	if bearer == "" || subtle.ConstantTimeCompare([]byte(hashToken(bearer)), []byte(rec.TokenSHA)) != 1 {
		return Record{}, ErrUnauthenticated
	}
	if !rec.Ended.IsZero() {
		return rec, ErrEnded
	}
	if r.RunsDir != "" {
		if _, err := os.Stat(filepath.Join(r.RunsDir, run, "exit")); err == nil {
			return rec, ErrEnded
		}
	}
	return rec, nil
}
