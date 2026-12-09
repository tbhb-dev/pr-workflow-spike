// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"fmt"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// prModel is the small Go model of the PR parent's step loop (go-testing-006, -010). It is a state machine over
// inputs (a PR read, an agent signal, a run's end, a merge result) that returns the effects the workflow must
// issue (start a run, post a review, merge, comment) and exposes the projection of PRView it must reach. It
// follows the design rules in docs/models/pr-workflow/README.md, written from the spec and the property
// records, not by copying workflows.go. Out of scope, by design: event signals (bookkeeping only), continue-as-new,
// and review parking after maxQuotaEvents (a model that reaches it marks itself unmodelled).
type prModel struct {
	react bool // the agent-react version marker: signals, verdicts and F17/F18 accounting
	T     config.Timeouts
	seed  string // a deliberately wrong rule, to show the comparison is not vacuous

	// the projection of PRView
	stage, head                                    string
	fixes, bases, reviews, runs, quota, unlaunched int
	children                                       int
	verdicts                                       map[string]string

	verdictAt  map[string]string
	lastHead   string
	ciDeadline time.Time
	queuedAt   time.Time
	headOfRead string // st.HeadSHA of the read being acted on

	awaiting  string // "read", "run", "merge", "done"
	pend      string // what the pending run is: base, fixconflict, fix, review
	bound     bool   // the harness matched the run's start effect to a real child
	active    string // run key of the bound run
	term      string // "" for a normal end, otherwise the error type
	unmodeled bool
}

// proj is what both sides are compared on.
type proj struct {
	Stage, Head                                    string
	Fixes, Bases, Reviews, Runs, Quota, Unlaunched int
	Children                                       int
	Verdicts                                       string
}

func newPRModel(react bool, t config.Timeouts) *prModel {
	return &prModel{react: react, T: t, stage: "start", verdicts: map[string]string{}, verdictAt: map[string]string{}, awaiting: "read"}
}

// fixLimit is the spike's limit of 3 fix runs (the design says 2: F16). The seed "fix-limit-4" is off by one.
func (m *prModel) fixLimit() int {
	if m.seed == "fix-limit-4" {
		return 4
	}
	return 3
}

func (m *prModel) project() proj {
	return proj{m.stage, m.head, m.fixes, m.bases, m.reviews, m.runs, m.quota, m.unlaunched, m.children, fmt.Sprint(m.verdicts)}
}

func projOf(v PRView) proj {
	return proj{v.Stage, v.Head, v.Fixes, v.Bases, v.Reviews, v.Runs, v.QuotaEvents, v.Unlaunched, len(v.Children), fmt.Sprint(v.Verdicts)}
}

type mInput struct {
	kind string // read, signal, run, merge
	st   wf.PRState
	now  time.Time
	sig  wf.AgentSignal
	res  wf.RunResult
	err  bool // the child ended in error / the merge activity failed
}

func (m *prModel) startRun(kind, key string) []string {
	m.awaiting, m.pend, m.bound, m.active = "run", kind, false, ""
	return []string{"run:" + key}
}

func (m *prModel) fail(term string) []string {
	m.awaiting, m.term = "done", term
	return nil
}

// Apply feeds one input and returns the effects the model requires next.
func (m *prModel) Apply(in mInput) []string {
	switch in.kind {
	case "signal":
		return m.signal(in.sig)
	case "read":
		return m.read(in.st, in.now)
	case "run":
		return m.runEnd(in.res, in.err)
	default:
		if in.err {
			delete(m.verdictAt, m.headOfRead)
		}
		m.awaiting = "read"
		return nil
	}
}

func (m *prModel) signal(s wf.AgentSignal) []string {
	if !m.react || (s.Kind != wf.VerdictApprove && s.Kind != wf.VerdictRequestChanges) {
		return nil
	}
	m.verdicts[s.Run] = s.Kind
	bound := m.awaiting == "run" && m.pend == "review" && m.bound
	if bound && (s.Run == m.active || m.seed == "verdict-any-run") {
		// F22: only a verdict from the run bound to this review step ends it.
		m.children++
		m.verdictAt[m.headOfRead] = s.Kind
		m.active, m.awaiting = "", "read"
		return []string{fmt.Sprintf("postreview:%s:%s", m.headOfRead, s.Kind)}
	}
	return nil
}

func (m *prModel) read(st wf.PRState, now time.Time) []string {
	m.headOfRead = st.HeadSHA
	if st.Merged || !st.Open {
		m.stage = map[bool]string{true: "merged", false: "closed"}[st.Merged]
		m.awaiting = "done"
		return nil
	}
	if st.HeadSHA != m.lastHead {
		m.lastHead, m.head = st.HeadSHA, st.HeadSHA
		m.ciDeadline = now.Add(m.T.CIWait)
	}
	switch {
	case st.InQueue:
		m.stage = "in_queue"
		if m.queuedAt.IsZero() {
			m.queuedAt = now
		}
		if now.Sub(m.queuedAt) > m.T.InQueue {
			return m.fail("StuckInQueue")
		}
		return nil
	case !m.queuedAt.IsZero():
		m.queuedAt = time.Time{}
	}
	if st.MergeableState == "dirty" || st.MergeableState == "behind" {
		if m.bases >= 3 {
			return m.fail("BaseMergeLimit")
		}
		m.bases++
		m.stage = "base_merge"
		return m.startRun("base", fmt.Sprintf("base/%d", m.bases))
	}
	switch st.CI {
	case "failure":
		if m.fixes >= m.fixLimit() {
			m.stage = "needs_human"
			m.fail("FixLimit")
			return []string{"comment"}
		}
		m.fixes++
		m.stage = "fix"
		m.runs++
		return m.startRun("fix", fmt.Sprintf("fix/%d", m.runs))
	case "none", "pending":
		m.stage = "ci"
		if now.After(m.ciDeadline) {
			return m.fail("CITimeout")
		}
		return nil
	}
	// CI is green at this head.
	if st.BlockedAtHead || m.verdictAt[st.HeadSHA] == wf.VerdictRequestChanges {
		m.stage = "changes_requested"
		if m.fixes >= m.fixLimit() {
			return m.fail("FixLimit")
		}
		m.fixes++
		m.runs++
		return m.startRun("fix", fmt.Sprintf("fix/%d", m.runs))
	}
	if !st.ApprovedAtHead && m.verdictAt[st.HeadSHA] != wf.VerdictApprove {
		if m.quota >= 5 {
			m.stage, m.unmodeled = "parked_quota", true
			return nil
		}
		if m.reviews >= 6 {
			return m.fail("ReviewLimit")
		}
		m.reviews++
		m.stage = "review"
		m.runs++
		return m.startRun("review", fmt.Sprintf("review/%d", m.runs))
	}
	m.stage = "merge"
	m.awaiting = "merge"
	return []string{"merge:" + st.HeadSHA}
}

// unlaunchedRun is F17: a run that never launched is not a spent round, a refusal ends the workflow.
func (m *prModel) unlaunchedRun(res wf.RunResult, err bool, spent *int) bool {
	refund := func() {
		if spent != nil && *spent > 0 && m.seed != "unlaunched-counts" {
			*spent--
		}
	}
	if res.LaunchError != "" {
		refund()
		m.stage = "launch_refused"
		m.fail(wf.ErrLaunchRefused)
		return true
	}
	if err || !res.Launched {
		refund()
		m.unlaunched++
		if m.unlaunched > 10 {
			m.fail("LaunchKeptFailing")
			return true
		}
	}
	return false
}

func (m *prModel) runEnd(res wf.RunResult, err bool) []string {
	m.children++
	pend := m.pend
	m.active, m.bound, m.awaiting = "", false, "read"
	switch pend {
	case "base":
		if err || !res.OK {
			m.runs++
			return m.startRun("fixconflict", fmt.Sprintf("fix-conflict/%d", m.runs))
		}
	case "fixconflict":
		if m.react {
			m.unlaunchedRun(res, err, nil)
		}
	case "fix":
		if m.react {
			m.unlaunchedRun(res, err, &m.fixes)
		}
	case "review":
		if m.react {
			if m.unlaunchedRun(res, err, &m.reviews) {
				return nil
			}
			if res.Quota {
				if m.reviews > 0 {
					m.reviews--
				}
				m.quota++
			}
		}
	}
	return nil
}
