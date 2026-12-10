// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package webhook is the GitHub receiver. It serves /github and nothing else: verify the HMAC, reduce
// the payload, publish to JetStream with the delivery ID as the message ID, record the delivery.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// Publisher is what the receiver needs from the bus.
type Publisher interface {
	Publish(ev wf.Event) (dup bool, err error)
	RecordDelivery(d model.Delivery)
}

const maxBody = 5 << 20

// Handler returns the /github handler. Anything else is a 404.
func Handler(secret []byte, repo string, p Publisher) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /github", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		d := model.Delivery{ID: r.Header.Get("X-GitHub-Delivery"), Event: r.Header.Get("X-GitHub-Event"), ReceivedAt: time.Now().UTC()}
		if !Verify(secret, body, r.Header.Get("X-Hub-Signature-256")) {
			d.Note = "bad signature"
			if d.ID != "" {
				p.RecordDelivery(d)
			}
			http.Error(w, "bad signature", http.StatusUnauthorized)
			return
		}
		d.Verified = true
		ev, err := Reduce(d.ID, d.Event, body)
		if err != nil || d.ID == "" {
			d.Note = "unreadable"
			p.RecordDelivery(d)
			http.Error(w, "unreadable", http.StatusBadRequest)
			return
		}
		d.Action, d.Repo, d.PR = ev.Action, ev.Repo, ev.PR
		// A trace is one event-driven step: it starts here, and the traceparent rides on the event to the router.
		ctx, span := telemetry.Tracer().Start(r.Context(), "webhook.receive", trace.WithNewRoot(), trace.WithAttributes(
			attribute.String("github.event", ev.Event), attribute.String("github.action", ev.Action),
			attribute.String("spike.delivery", d.ID)), trace.WithAttributes(telemetry.Keys{Repo: ev.Repo, PR: ev.PR, Issue: ev.Issue, Head: ev.HeadSHA}.Attrs()...))
		defer span.End()
		telemetry.Count(ctx, "spike_webhook_total", "event", ev.Event, "action", ev.Action)
		ev.Traceparent = telemetry.Inject(ctx)
		if ev.Repo != repo {
			d.Note = "other repo"
			p.RecordDelivery(d)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		dup, err := p.Publish(ev)
		if err != nil {
			d.Note = "publish failed: " + err.Error()
			p.RecordDelivery(d)
			http.Error(w, "try again", http.StatusServiceUnavailable) // GitHub redelivers on its own schedule
			return
		}
		d.Published, d.Duplicate = true, dup
		p.RecordDelivery(d)
		w.WriteHeader(http.StatusAccepted)
	})
	return mux
}

// Verify checks X-Hub-Signature-256 in constant time.
func Verify(secret, body []byte, header string) bool {
	if len(secret) == 0 || !strings.HasPrefix(header, "sha256=") {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(header, "sha256="))
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return hmac.Equal(m.Sum(nil), want)
}

// Sign makes the header value for a body; tests and the scripted deliveries use it.
func Sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

var queueRef = regexp.MustCompile(`/pr-(\d+)-`)

type payload struct {
	Action     string `json:"action"`
	Reason     string `json:"reason"` // pull_request dequeued: why the PR left the merge queue
	Number     int    `json:"number"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest *struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
	} `json:"pull_request"`
	Issue *struct {
		Number int `json:"number"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		PullRequest *struct{} `json:"pull_request"`
	} `json:"issue"`
	Comment *struct {
		Body string `json:"body"`
	} `json:"comment"`
	Label *struct {
		Name string `json:"name"`
	} `json:"label"`
	CheckSuite *struct {
		HeadSHA      string `json:"head_sha"`
		HeadBranch   string `json:"head_branch"`
		Conclusion   string `json:"conclusion"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
	} `json:"check_suite"`
	CheckRun *struct {
		HeadSHA      string `json:"head_sha"`
		Conclusion   string `json:"conclusion"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
		CheckSuite struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	} `json:"check_run"`
	WorkflowRun *struct {
		ID           int64  `json:"id"`
		Conclusion   string `json:"conclusion"`
		HeadSHA      string `json:"head_sha"`
		HeadBranch   string `json:"head_branch"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
	} `json:"workflow_run"`
	MergeGroup *struct {
		HeadSHA string `json:"head_sha"`
		HeadRef string `json:"head_ref"`
	} `json:"merge_group"`
	Ref   string `json:"ref"`
	After string `json:"after"`
}

// Reduce keeps what routing needs from a payload.
func Reduce(id, event string, body []byte) (wf.Event, error) {
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		return wf.Event{}, err
	}
	ev := wf.Event{DeliveryID: id, Event: event, Action: p.Action, Repo: p.Repository.FullName}
	first := func(prs []struct {
		Number int `json:"number"`
	}) int {
		if len(prs) > 0 {
			return prs[0].Number
		}
		return 0
	}
	// A merge group's checks run on the queue ref, which carries no pull request: the ref names it.
	queuePR := func(ref string) int {
		if m := queueRef.FindStringSubmatch(ref); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
		return 0
	}
	switch {
	case p.PullRequest != nil:
		ev.PR, ev.HeadSHA, ev.Branch, ev.Reason = p.PullRequest.Number, p.PullRequest.Head.SHA, p.PullRequest.Head.Ref, p.Reason
		if p.Label != nil {
			ev.Label = p.Label.Name
		}
	case p.CheckSuite != nil:
		ev.PR, ev.HeadSHA, ev.Branch, ev.Conclusion = first(p.CheckSuite.PullRequests), p.CheckSuite.HeadSHA, p.CheckSuite.HeadBranch, p.CheckSuite.Conclusion
		if ev.PR == 0 {
			ev.PR = queuePR(ev.Branch)
		}
	case p.CheckRun != nil:
		ev.PR, ev.HeadSHA, ev.Conclusion = first(p.CheckRun.PullRequests), p.CheckRun.HeadSHA, p.CheckRun.Conclusion
		if ev.PR == 0 {
			ev.PR = queuePR(p.CheckRun.CheckSuite.HeadBranch)
			if ev.PR > 0 {
				ev.Branch = p.CheckRun.CheckSuite.HeadBranch
			}
		}
	case p.WorkflowRun != nil:
		ev.PR, ev.HeadSHA, ev.Branch = first(p.WorkflowRun.PullRequests), p.WorkflowRun.HeadSHA, p.WorkflowRun.HeadBranch
		ev.Conclusion, ev.RunID = p.WorkflowRun.Conclusion, p.WorkflowRun.ID
		if ev.PR == 0 {
			ev.PR = queuePR(ev.Branch)
		}
	case p.MergeGroup != nil:
		ev.HeadSHA, ev.Branch, ev.Reason = p.MergeGroup.HeadSHA, p.MergeGroup.HeadRef, p.Reason
		ev.PR = queuePR(p.MergeGroup.HeadRef)
	case p.Issue != nil && p.Issue.PullRequest == nil:
		ev.Issue = p.Issue.Number
		for _, l := range p.Issue.Labels {
			if l.Name == "ready" {
				ev.Branch = "ready" // the label that makes the issue Ready: the Intake trigger
			}
		}
		if p.Label != nil {
			ev.Label = p.Label.Name
		}
	case p.Issue != nil:
		ev.PR = p.Issue.Number
		if p.Comment != nil && strings.TrimSpace(p.Comment.Body) == "/restart" && p.Action == "created" {
			ev.Command = wf.LabelRestart
		}
	case event == "push":
		ev.Branch, ev.HeadSHA = strings.TrimPrefix(p.Ref, "refs/heads/"), p.After
	}
	return ev, nil
}
