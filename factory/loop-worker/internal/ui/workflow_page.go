// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// temporalUI returns the link to a workflow's page in the Temporal web UI.
func temporalUI(id, runID string) string {
	base := os.Getenv("SPIKE_TEMPORAL_UI")
	if base == "" {
		base = "http://127.0.0.1:8233"
	}
	ns := os.Getenv("TEMPORAL_NAMESPACE")
	if ns == "" {
		ns = "default"
	}
	u := strings.TrimRight(base, "/") + "/namespaces/" + url.PathEscape(ns) + "/workflows/" + url.PathEscape(id)
	if runID != "" {
		u += "/" + url.PathEscape(runID) + "/history"
	}
	return u
}

var prRe = regexp.MustCompile(`PR #(\d+)`)

// workflowPage serves /workflow?id=<id> for pr/ workflows: diagram, steps, children, timeline.
func (s *server) workflowPage(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	data := struct {
		Title, Err string
		D          *PRDetail
		Diagram    template.HTML
		Build      string
	}{Title: "PR workflow " + id}
	switch {
	case s.viz == nil:
		data.Err = "no Temporal inspector configured"
	case !strings.HasPrefix(id, "pr/"):
		data.Err = "only pr/ workflows have a state machine"
	default:
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		d, err := s.viz.PR(ctx, id)
		if err != nil {
			data.Err = "reading " + id + ": " + err.Error()
			break
		}
		data.D = d
		data.Build = s.buildFor(ctx, id)
		data.Diagram = diagramSVG(d, data.Build)
	}
	render(w, "workflow", data)
}

// buildFor finds the build workflow that opened this PR: Build records "PR #n" in its result.
// It returns the issue number as text, or "".
func (s *server) buildFor(ctx context.Context, prID string) string {
	// prID is pr/<owner>/<repo>/<n>
	i := strings.LastIndex(prID, "/")
	if i < 0 || s.d.Visibility == nil {
		return ""
	}
	repo, n := prID[len("pr/"):i], prID[i+1:]
	rows, err := s.d.Visibility.List(ctx, "WorkflowId STARTS_WITH 'build/"+quote(repo)+"/' AND ExecutionStatus = 'Completed'")
	if err != nil {
		return ""
	}
	for _, row := range rows {
		evs, err := s.viz.In.History(ctx, row.ID, "")
		if err != nil {
			continue
		}
		if len(evs) == 0 {
			continue
		}
		if m := walk(row.ID, evs).Result; m != nil {
			if g := prRe.FindStringSubmatch(str(m, "Detail")); g != nil && g[1] == n {
				// build/<owner>/<repo>/<issue>/<k>
				parts := strings.Split(row.ID, "/")
				if len(parts) >= 2 {
					return parts[len(parts)-2]
				}
			}
		}
	}
	return ""
}

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	numRe  = regexp.MustCompile(`^[0-9]+$`)
)

// prURL is the GitHub page of pull request n in repo (owner/repo); "" when either is missing or malformed.
func prURL(repo, n string) string {
	if !repoRe.MatchString(repo) || !numRe.MatchString(n) {
		return ""
	}
	return "https://github.com/" + repo + "/pull/" + n
}

// prFromID splits a PR workflow id, pr/<owner>/<repo>/<n>, into its repo and number.
func prFromID(id string) (repo, n string) {
	rest, ok := strings.CutPrefix(id, "pr/")
	if !ok {
		return "", ""
	}
	i := strings.LastIndex(rest, "/")
	if i < 0 {
		return "", ""
	}
	return rest[:i], rest[i+1:]
}
