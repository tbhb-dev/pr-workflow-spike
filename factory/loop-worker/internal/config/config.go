// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package config reads the service's settings from flags and the environment. The design's
// timeouts (Q's table) are defaults here and every one can be shortened by an environment
// variable, so the kill tests don't take an hour. That is a spike choice, recorded in the README.
package config

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Timeouts are the design's timers. Each is overridable as SPIKE_T_<NAME> in Go duration syntax.
type Timeouts struct {
	ClaimScheduleToStart time.Duration // Q: claim-<host> 2 min, then the class queue
	RunScheduleToStart   time.Duration // Q: runs-<host> 5 min, then the host-loss path
	ProvisionalLease     time.Duration // Q: an unconfirmed lease frees itself after 10 min
	Reconcile            time.Duration // P: 15 min
	CIWait               time.Duration // P: 45 min per new head
	Stall                time.Duration // P: 30 min
	NoSlotRetry          time.Duration // P: 15 min after no_slot
	SlotGrant            time.Duration // P: 60 min for a grant
	InQueue              time.Duration // P: 90 min in the queue
	Heartbeat            time.Duration // Q: 30 s heartbeats, 2 min heartbeat timeout
	HeartbeatTimeout     time.Duration
	RunDeadline          time.Duration // profile time limit plus the grace
	Refusal              time.Duration // K: 5 min after a refused reservation
	Liveness             time.Duration // F24: how often reservations and leases are checked against their workflows
	ReviewWait           time.Duration // P: p95 of a review run (30 min); then reconcile against GitHub reviews
	MainWait             time.Duration // P: 20 min for main's runs on the merge commit
	Redeliver            time.Duration // how often failed webhook deliveries are redelivered
	Debounce             time.Duration // a PR workflow waits this long after a wake event, so a burst runs one read
}

// Config is everything one service instance needs.
type Config struct {
	Instance   string // "edge" or "worker": the instance's own name
	Host       string // the stand-in host name; names the claim-<host> and runs-<host> queues
	Class      string // the host class; names the runs-<class> queue
	Version    string
	BuildID    string // worker-versioning build id (SPIKE_BUILD_ID); empty runs unversioned, as before round 6b
	Deployment string // worker deployment name (SPIKE_DEPLOYMENT)

	Webhook, NATS, Worker, UI, AgentAPI bool // roles

	TemporalAddress, Namespace string
	NATSURL                    string
	StateDir                   string
	Repo                       string // owner/name
	WebhookAddr, UIAddr        string
	AgentAPIAddr               string // loopback only
	WebhookSecretFile          string
	AppID, InstallationID      string
	AppKeyFile                 string // tests only; the service reads the key from AppOPRef
	GitHubCeiling              int    // SPIKE_GH_CEILING: GitHub requests per hour per process; 0 takes the client's default
	AppOPRef                   string // "vault/item" in 1Password Connect holding app_id and private_key
	ReviewsOPRef               string // the reviews App (posts the model review run's review); empty = no reviews App
	AutoOPRef                  string // the tier 0 approver App (mechanical PRs only); wired, unused unless a tier 0 case exists

	MaxRuns     int
	PressureMax float64 // load per core above which the gate refuses a claim
	Ramp        time.Duration

	AgentHosts   []string // Linux agent hosts for tbhbdev agent launch, tried in order
	LauncherURL  string   // when set, launches go to the host-side shim instead of exec
	GitleaksPath string

	// The local launcher (agent runs on this machine).
	LocalRuns    bool          // SPIKE_LOCAL_RUNS=1: launch with the in-process launcher, not a shim
	ClaudeTokens string        // directory of oauth-token.<account>
	MimirURL     string        // meter endpoint; empty = unreadable
	RunCap       int           // concurrent agent runs
	RunTimeout   time.Duration // hard timeout per run
	ServiceURL   string        // the agent API as a run sees it
	RunPath      string        // PATH inside a run
	ClaudeBin    string

	T Timeouts
}

func dur(name string, def time.Duration) time.Duration {
	if v := os.Getenv("SPIKE_T_" + name); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// Parse reads the arguments after the `serve` leaf.
func Parse(args []string) (*Config, error) {
	c := &Config{Version: "spike-1", BuildID: os.Getenv("SPIKE_BUILD_ID"), Deployment: env("SPIKE_DEPLOYMENT", "spike-loop")}
	if c.BuildID != "" {
		c.Version = c.BuildID
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&c.Instance, "instance", env("SPIKE_INSTANCE", "edge"), "this instance's name")
	fs.StringVar(&c.Host, "host", env("SPIKE_HOST", "spikehost-a"), "stand-in host name")
	fs.StringVar(&c.Class, "class", env("SPIKE_CLASS", "default"), "host class")
	fs.BoolVar(&c.Webhook, "webhook", false, "run the webhook receiver")
	fs.BoolVar(&c.NATS, "nats", false, "run the NATS consumer (and publish webhooks to JetStream)")
	fs.BoolVar(&c.Worker, "worker", false, "run the Temporal worker")
	fs.BoolVar(&c.UI, "ui", false, "run the read-only web UI")
	fs.StringVar(&c.WebhookAddr, "webhook-addr", env("SPIKE_WEBHOOK_ADDR", ":8080"), "webhook listen address")
	fs.StringVar(&c.UIAddr, "ui-addr", env("SPIKE_UI_ADDR", "127.0.0.1:8090"), "UI listen address (loopback only)")
	fs.BoolVar(&c.AgentAPI, "agent-api", false, "run the agent API (/agent/v1/*) on its own loopback listener")
	fs.StringVar(&c.AgentAPIAddr, "agent-api-addr", env("SPIKE_AGENT_API_ADDR", "127.0.0.1:8091"), "agent API listen address (loopback only)")
	maxRuns, _ := strconv.Atoi(env("SPIKE_MAX_RUNS", "2"))
	fs.IntVar(&c.MaxRuns, "max-runs", maxRuns, "leases this host may hold")
	pmax, _ := strconv.ParseFloat(env("SPIKE_PRESSURE_MAX", "1.5"), 64)
	fs.Float64Var(&c.PressureMax, "pressure-max", pmax, "load per core above which a claim is refused")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	c.TemporalAddress = env("TEMPORAL_ADDRESS", "127.0.0.1:7233")
	c.Namespace = env("TEMPORAL_NAMESPACE", "default")
	c.NATSURL = env("NATS_URL", "nats://127.0.0.1:4222")
	c.StateDir = env("SPIKE_STATE_DIR", "")
	c.Repo = env("SPIKE_REPO", "tbhb-dev/pr-workflow-spike")
	c.WebhookSecretFile = os.Getenv("SPIKE_WEBHOOK_SECRET_FILE")
	c.AppID = os.Getenv("SPIKE_GITHUB_APP_ID")
	c.InstallationID = os.Getenv("SPIKE_GITHUB_INSTALLATION_ID")
	c.AppKeyFile = os.Getenv("SPIKE_GITHUB_APP_KEY_FILE")
	c.GitHubCeiling, _ = strconv.Atoi(os.Getenv("SPIKE_GH_CEILING"))
	c.AppOPRef = os.Getenv("SPIKE_APP_OP_REF")
	c.ReviewsOPRef = os.Getenv("SPIKE_REVIEWS_APP_OP_REF")
	c.AutoOPRef = os.Getenv("SPIKE_AUTO_APP_OP_REF")
	c.LauncherURL = os.Getenv("SPIKE_LAUNCHER_URL")
	c.GitleaksPath = env("SPIKE_GITLEAKS", "gitleaks")
	c.LocalRuns = os.Getenv("SPIKE_LOCAL_RUNS") == "1"
	home, _ := os.UserHomeDir()
	c.ClaudeTokens = env("SPIKE_CLAUDE_TOKEN_DIR", home+"/.config/claude-agent")
	c.MimirURL = os.Getenv("SPIKE_MIMIR_URL")
	c.RunCap, _ = strconv.Atoi(env("SPIKE_RUN_CAP", "3"))
	c.RunTimeout = dur("RUN_TIMEOUT", 40*time.Minute)
	c.ServiceURL = env("SPIKE_SERVICE_URL", "http://127.0.0.1:8091")
	c.ClaudeBin = os.Getenv("SPIKE_CLAUDE_BIN")
	c.RunPath = env("SPIKE_RUN_PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	for _, h := range strings.Split(os.Getenv("SPIKE_AGENT_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			c.AgentHosts = append(c.AgentHosts, h)
		}
	}
	c.Ramp = dur("RAMP", 2*time.Minute)
	c.T = Timeouts{
		ClaimScheduleToStart: dur("CLAIM_STS", 2*time.Minute),
		RunScheduleToStart:   dur("RUN_STS", 5*time.Minute),
		ProvisionalLease:     dur("PROVISIONAL", 10*time.Minute),
		Reconcile:            dur("RECONCILE", 15*time.Minute),
		CIWait:               dur("CI_WAIT", 45*time.Minute),
		Stall:                dur("STALL", 30*time.Minute),
		NoSlotRetry:          dur("NO_SLOT", 15*time.Minute),
		SlotGrant:            dur("SLOT_GRANT", 60*time.Minute),
		InQueue:              dur("IN_QUEUE", 90*time.Minute),
		Heartbeat:            dur("HEARTBEAT", 30*time.Second),
		HeartbeatTimeout:     dur("HEARTBEAT_TIMEOUT", 2*time.Minute),
		RunDeadline:          dur("RUN_DEADLINE", 90*time.Minute),
		Refusal:              dur("REFUSAL", 5*time.Minute),
		Liveness:             dur("LIVENESS", 30*time.Second),
		ReviewWait:           dur("REVIEW_WAIT", 30*time.Minute),
		MainWait:             dur("MAIN_WAIT", 20*time.Minute),
		Debounce:             dur("DEBOUNCE", 3*time.Second),
		Redeliver:            dur("REDELIVER", 60*time.Second),
	}
	if c.StateDir == "" {
		return nil, fmt.Errorf("SPIKE_STATE_DIR is required")
	}
	if !(c.Webhook || c.NATS || c.Worker || c.UI || c.AgentAPI) {
		return nil, fmt.Errorf("turn at least one role on: --webhook --nats --worker --ui --agent-api")
	}
	return c, nil
}

// Queues returns the task queue names derived from the host and class.
func (c *Config) Queues() Queues {
	return Queues{
		Loops: "loops", Github: "loops-github",
		Class: "runs-" + c.Class, Claim: "claim-" + c.Host, Runs: "runs-" + c.Host,
	}
}

// Queues are the Temporal task queues of L's table that the spike uses.
type Queues struct{ Loops, Github, Class, Claim, Runs string }

// ClaimQueue and RunsQueue name another host's queues, for workflow code.
func ClaimQueue(host string) string  { return "claim-" + host }
func RunsQueue(host string) string   { return "runs-" + host }
func ClassQueue(class string) string { return "runs-" + class }
