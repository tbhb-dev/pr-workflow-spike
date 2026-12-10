// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package triage classifies a failure: a CI job, a workflow or an activity. A mechanical stage (the CI
// classifier and a rule table) goes first; only what stays unknown goes to a cheap model. The Result is the
// whole output. This package does not call the policy engine; Result.RerunInput builds the rerun policy's input.
package triage

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/classify"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
)

// Class is a CI failure taxonomy class.
type Class string

const (
	Defect     Class = "defect"
	CheckGap   Class = "check_gap"
	FlakeInfra Class = "flake_infra"
	BaseDrift  Class = "base_drift"
	Loop       Class = "loop"
	Unknown    Class = "unknown"
)

// Classes a model may choose from.
var modelClasses = map[Class]bool{Defect: true, CheckGap: true, FlakeInfra: true, BaseDrift: true, Loop: true, Unknown: true}

// Source of a decision.
const (
	SourceRule  = "rule"
	SourceModel = "model"
)

// Fault names a known or newly seen failure signature.
type Fault struct {
	Name      string `json:"name"`
	Signature string `json:"signature,omitempty"`
}

// Result is the whole output of triage.
type Result struct {
	Class      Class   `json:"class"`
	Source     string  `json:"source"`
	Confidence float64 `json:"confidence"`
	Rule       string  `json:"rule,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Fault      *Fault  `json:"fault,omitempty"`
}

// Failure is one thing that went wrong. Kind is "ci", "workflow" or "activity".
type Failure struct {
	Kind string
	// OnMain is true when the failure happened on main, not on a PR branch.
	OnMain bool
	// CI job.
	Job         string
	Log         string
	Annotations []classify.Annotation
	// Workflow and activity failures.
	ErrType string // Temporal error type: ApplicationError, TimeoutError, PanicError, ...
	AppType string // application error type, e.g. lease_expired
	Message string
}

// ciClass is the one table mapping the CI classifier's classes onto the taxonomy.
var ciClass = map[classify.Class]Class{
	classify.RunnerLost:     FlakeInfra,
	classify.Network:        FlakeInfra,
	classify.CacheIO:        FlakeInfra,
	classify.GitHub5xx:      FlakeInfra,
	classify.Timeout:        FlakeInfra,
	classify.Compile:        Defect,
	classify.TestAssertion:  Defect,
	classify.Lint:           Defect,
	classify.GeneratedDrift: BaseDrift,
	classify.SizeLimit:      CheckGap,
}

type wfRule struct {
	name  string
	class Class
	hint  string // the response the rule implies
	fault string
	// match is run against "errtype|apptype|message", lower-cased.
	re *regexp.Regexp
}

func wr(name string, c Class, hint, fault, pat string) wfRule {
	return wfRule{name, c, hint, fault, regexp.MustCompile(`(?i)` + pat)}
}

// wfRules run in order; the first match wins.
var wfRules = []wfRule{
	wr("nil-panic", Defect, "fix the code", "nil_pointer_panic", `panic.*nil pointer|nil pointer dereference`),
	wr("fix-limit", Loop, "stop and escalate", "fix_limit_reached", `fix limit`),
	wr("already-completed", FlakeInfra, "drop: the work is done", "workflow_already_completed", `workflow execution already completed`),
	wr("lease-expired", FlakeInfra, "rerun", "lease_expired", `lease_expired|lease expired`),
	wr("schedule-to-start", FlakeInfra, "rerun when a worker is free", "schedule_to_start_timeout", `schedule[_ -]?to[_ -]?start`),
	wr("launcher-refused", FlakeInfra, "retry on another host or later", "launcher_refused", `launch refused by host admission|launcher refus`),
	wr("rate-limit", FlakeInfra, "rerun after backoff", "rate_limited", `rate limit|secondary rate|\b429\b`),
	wr("github-deadline", FlakeInfra, "rerun", "github_call_deadline", `(?:github|api\.github\.com|ghclient).*context deadline exceeded|context deadline exceeded.*(?:github|api\.github\.com|ghclient)`),
	wr("merge-conflict", BaseDrift, "rebase on main", "merge_conflict", `merge conflict|branch is behind|not up to date with base`),
	wr("check-missing", CheckGap, "add or fix the check", "required_check_missing", `required check .*(?:missing|never reported|not reported)`),
}

// Mechanical is the rule stage. ok is false when no rule knows the failure.
func Mechanical(f Failure) (Result, bool) {
	if f.Kind == "ci" {
		c, ev := classify.Classify(f.Job, f.Log, f.Annotations)
		if c == classify.Unknown {
			return Result{}, false
		}
		t := ciClass[c]
		return Result{Class: t, Source: SourceRule, Confidence: 1, Rule: ev.Rule, Reason: string(c) + ": " + ev.Line,
			Fault: &Fault{Name: string(c)}}, true
	}
	text := f.ErrType + "|" + f.AppType + "|" + f.Message
	for _, ru := range wfRules {
		if ru.re.MatchString(text) {
			return Result{Class: ru.class, Source: SourceRule, Confidence: 1, Rule: ru.name, Reason: ru.hint,
				Fault: &Fault{Name: ru.fault}}, true
		}
	}
	return Result{}, false
}

// Asker runs the model stage: one single-shot brief in, the model's raw answer out.
type Asker interface {
	Ask(ctx context.Context, name, brief string) (string, error)
}

// Triager runs the whole path.
type Triager struct {
	Model  Asker // nil means unknown stays unknown
	State  string
	Logger *slog.Logger
}

// Triage classifies f, records the decision and returns it.
func (t *Triager) Triage(ctx context.Context, f Failure) Result {
	ctx, span := telemetry.Tracer().Start(ctx, "triage")
	defer span.End()
	res, ok := Mechanical(f)
	if !ok {
		res = t.model(ctx, f)
	}
	t.record(ctx, f, res)
	span.SetAttributes(attribute.String("triage.source", res.Source), attribute.String("triage.class", string(res.Class)),
		attribute.Float64("triage.confidence", res.Confidence), attribute.String("triage.rule", res.Rule))
	return res
}

func (t *Triager) model(ctx context.Context, f Failure) Result {
	unknown := Result{Class: Unknown, Source: SourceModel}
	if t.Model == nil {
		unknown.Source, unknown.Reason = SourceRule, "no rule matched and no model configured"
		return unknown
	}
	brief := Brief(f)
	raw, err := t.Model.Ask(ctx, "spike-triage-"+shortHash(brief), brief)
	if err != nil {
		unknown.Reason = "model run failed: " + err.Error()
		return unknown
	}
	res, nf, err := ParseAnswer(raw, f.OnMain)
	if err != nil {
		unknown.Reason = "unparsable model answer: " + err.Error()
		return unknown
	}
	if nf != nil {
		if err := t.appendFault(*nf); err != nil && t.Logger != nil {
			t.Logger.Error("triage: faults.jsonl", "err", err)
		}
	}
	return res
}

func (t *Triager) appendFault(nf Fault) error {
	if err := os.MkdirAll(t.State, 0o755); err != nil {
		return err
	}
	fh, err := os.OpenFile(filepath.Join(t.State, "faults.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	b, _ := json.Marshal(nf)
	_, err = fh.Write(append(b, '\n'))
	return err
}

// decision is the counter's third label.
func decision(r Result) string {
	switch {
	case r.Class == Unknown && r.Fault != nil:
		return "new_fault"
	case r.Class == Unknown:
		return "unknown"
	}
	return "classified"
}

func (t *Triager) record(ctx context.Context, f Failure, r Result) {
	d := decision(r)
	telemetry.Count(ctx, "spike_triage_total", "source", r.Source, "class", string(r.Class), "decision", d)
	l := t.Logger
	if l == nil {
		l = slog.Default()
	}
	l.InfoContext(ctx, "triage", "kind", f.Kind, "source", r.Source, "class", string(r.Class), "decision", d,
		"confidence", r.Confidence, "rule", r.Rule, "reason", r.Reason)
}

func shortHash(s string) string {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(s[i])) * 1099511628211
	}
	const hex = "0123456789abcdef"
	var b [10]byte
	for i := range b {
		b[i] = hex[h&15]
		h >>= 4
	}
	return string(b[:])
}

// Brief is the single-shot prompt for the model stage.
func Brief(f Failure) string {
	var b strings.Builder
	b.WriteString("You triage one failure of an automated PR workflow. Do not use tools. Answer with one JSON object and nothing else.\n")
	b.WriteString("Classes: defect (the code is wrong), check_gap (a check is missing or wrong), flake_infra (infrastructure, a rerun can pass), base_drift (main moved), loop (the automation is repeating itself), unknown.\n")
	b.WriteString(`Answer {"class": "<class>", "confidence": <0..1>, "reason": "<short>"} or, if this is a failure you have no class for, {"new_fault": {"name": "<snake_case>", "signature": "<stable message fragment>"}}.` + "\n")
	if f.OnMain {
		b.WriteString("This failure happened on main: do not answer loop or flake_infra.\n")
	}
	b.WriteString("\nKind: " + f.Kind + "\n")
	if f.Kind == "ci" {
		b.WriteString("Job: " + f.Job + "\nLog excerpt:\n" + clip(f.Log, 4000) + "\n")
		for _, a := range f.Annotations {
			b.WriteString(a.Path + ": " + a.Message + "\n")
		}
	} else {
		b.WriteString("Error type: " + f.ErrType + "\nApplication error type: " + f.AppType + "\nMessage: " + clip(f.Message, 2000) + "\n")
	}
	return b.String()
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

type answer struct {
	Class      *string  `json:"class"`
	Confidence *float64 `json:"confidence"`
	Reason     string   `json:"reason"`
	NewFault   *Fault   `json:"new_fault"`
}

// ParseAnswer reads a model answer strictly: the whole text is one JSON object with known fields, the class
// is one of the listed ones, confidence is in [0,1], and on main neither loop nor flake_infra is allowed.
// Anything else is an error. A new-fault answer returns class unknown, confidence 0 and the fault to record.
func ParseAnswer(raw string, onMain bool) (Result, *Fault, error) {
	var a answer
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return Result{}, nil, err
	}
	if dec.More() {
		return Result{}, nil, errTrailing
	}
	switch {
	case a.NewFault != nil && a.Class == nil && a.Confidence == nil:
		nf := *a.NewFault
		if nf.Name == "" || nf.Signature == "" {
			return Result{}, nil, errBad("new_fault needs name and signature")
		}
		return Result{Class: Unknown, Source: SourceModel, Reason: a.Reason, Fault: &nf}, &nf, nil
	case a.Class != nil && a.Confidence != nil && a.NewFault == nil:
		c := Class(*a.Class)
		if !modelClasses[c] {
			return Result{}, nil, errBad("class " + *a.Class + " is not listed")
		}
		if *a.Confidence < 0 || *a.Confidence > 1 {
			return Result{}, nil, errBad("confidence out of range")
		}
		res := Result{Class: c, Source: SourceModel, Confidence: *a.Confidence, Reason: a.Reason}
		if onMain && (c == Loop || c == FlakeInfra) {
			res.Class, res.Confidence = Unknown, 0
			res.Reason = "model said " + string(c) + " for a failure on main; refused. " + a.Reason
		}
		return res, nil, nil
	}
	return Result{}, nil, errBad("answer must hold class and confidence, or new_fault")
}

type errBad string

func (e errBad) Error() string { return string(e) }

const errTrailing = errBad("trailing text after the JSON answer")

// ClassOf maps a CI classifier class onto the taxonomy; a taxonomy class is returned as is, and a class the
// table does not know is Unknown.
func ClassOf(c classify.Class) Class {
	if modelClasses[Class(c)] {
		return Class(c)
	}
	if t, ok := ciClass[c]; ok {
		return t
	}
	return Unknown
}

// RerunClassOf is the class the rerun policy is asked about for a CI job the classifier labelled c. It is
// ClassOf, except generated_drift: the classifier says a rerun fails the same way, so it is not the taxonomy's
// base_drift (a first-time base_drift is rerun once), it is a defect to fix.
func RerunClassOf(c classify.Class) Class {
	if c == classify.GeneratedDrift {
		return Defect
	}
	return ClassOf(c)
}

// RerunInput is the rerun policy's input for this result. Source and confidence come from triage; the counts
// come from the caller, which knows the job's history.
func (r Result) RerunInput(onMain bool, priorAttempts, mainSameClass int) map[string]any {
	return map[string]any{"class": string(r.Class), "source": r.Source, "confidence": r.Confidence,
		"prior_attempts": priorAttempts, "main_same_class": mainSameClass, "on_main": onMain}
}
