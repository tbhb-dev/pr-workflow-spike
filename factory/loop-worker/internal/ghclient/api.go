// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func repoPath(repo string) (string, error) {
	if !repoRe.MatchString(repo) {
		return "", fmt.Errorf("ghclient: bad repo %q", repo)
	}
	return "/repos/" + repo, nil
}

// MergeQueueEntry is a PR's place in a merge queue.
type MergeQueueEntry struct {
	ID       string `json:"id"`
	Position int    `json:"position"`
	State    string `json:"state"`
}

// PR is the state the workflows read. Mergeable is nil while GitHub computes it.
type PR struct {
	Number           int
	State            string
	Draft            bool
	Merged           bool
	Mergeable        *bool
	MergeableState   string
	HeadSHA, HeadRef string
	BaseRef, BaseSHA string
	Title, Body      string
	Labels           []string
	NodeID           string
	MergeSHA         string // merge_commit_sha: on main once the PR is merged

	// From GraphQL (GetPR only).
	ReviewDecision   string // APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or ""
	AutoMergeEnabled bool
	MergeQueueEntry  *MergeQueueEntry
}

type restPR struct {
	Number         int                       `json:"number"`
	State          string                    `json:"state"`
	Draft          bool                      `json:"draft"`
	Merged         bool                      `json:"merged"`
	Mergeable      *bool                     `json:"mergeable"`
	MergeableState string                    `json:"mergeable_state"`
	Title          string                    `json:"title"`
	Body           string                    `json:"body"`
	NodeID         string                    `json:"node_id"`
	MergeCommitSHA string                    `json:"merge_commit_sha"`
	Head           struct{ SHA, Ref string } `json:"head"`
	Base           struct{ SHA, Ref string } `json:"base"`
	Labels         []struct{ Name string }   `json:"labels"`
}

func (r restPR) pr() PR {
	p := PR{Number: r.Number, State: r.State, Draft: r.Draft, Merged: r.Merged, Mergeable: r.Mergeable,
		MergeableState: r.MergeableState, HeadSHA: r.Head.SHA, HeadRef: r.Head.Ref, BaseSHA: r.Base.SHA,
		BaseRef: r.Base.Ref, Title: r.Title, Body: r.Body, NodeID: r.NodeID, MergeSHA: r.MergeCommitSHA}
	for _, l := range r.Labels {
		p.Labels = append(p.Labels, l.Name)
	}
	return p
}

func (c *Client) restPR(ctx context.Context, repo string, n int, fresh bool) (PR, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return PR{}, err
	}
	raw, _, err := c.get(ctx, rp+"/pulls/"+strconv.Itoa(n), fresh)
	if err != nil {
		return PR{}, err
	}
	var r restPR
	if err := json.Unmarshal(raw, &r); err != nil {
		return PR{}, errors.New("ghclient: bad pull response")
	}
	return r.pr(), nil
}

const prStateQuery = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $n) {
      reviewDecision
      autoMergeRequest { enabledAt }
      mergeQueueEntry { id position state }
    }
  }
}`

// GetPR reads a pull request: REST for the fields, GraphQL for the review
// decision, auto-merge and merge-queue entry.
func (c *Client) GetPR(ctx context.Context, repo string, n int) (PR, error) {
	p, err := c.restPR(ctx, repo, n, false)
	if err != nil {
		return PR{}, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	data, err := c.graphql(ctx, prStateQuery, map[string]any{"owner": owner, "name": name, "n": n})
	if err != nil {
		return PR{}, err
	}
	var d struct {
		Repository struct {
			PullRequest struct {
				ReviewDecision  string           `json:"reviewDecision"`
				AutoMerge       *json.RawMessage `json:"autoMergeRequest"`
				MergeQueueEntry *MergeQueueEntry `json:"mergeQueueEntry"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return PR{}, errors.New("ghclient: bad pull request GraphQL data")
	}
	g := d.Repository.PullRequest
	p.ReviewDecision, p.MergeQueueEntry = g.ReviewDecision, g.MergeQueueEntry
	p.AutoMergeEnabled = g.AutoMerge != nil && string(*g.AutoMerge) != "null"
	return p, nil
}

// CheckRun is one check run of a commit.
type CheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// Checks is the roll-up of a commit's check runs. Conclusion is "none" (no
// runs), "pending" (any not completed), "failure" (any failed, cancelled,
// timed out or needing action) or "success".
type Checks struct {
	Runs       []CheckRun
	Conclusion string
}

// ChecksForSHA lists the check runs of a commit and rolls them up.
func (c *Client) ChecksForSHA(ctx context.Context, repo, sha string) (Checks, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return Checks{}, err
	}
	var out Checks
	err = paginateInto(ctx, c, rp+"/commits/"+url.PathEscape(sha)+"/check-runs?per_page=100", func(r CheckRun) error {
		out.Runs = append(out.Runs, r)
		return nil
	})
	if err != nil {
		return Checks{}, err
	}
	out.Conclusion = "none"
	if len(out.Runs) > 0 {
		out.Conclusion = "success"
	}
	for _, r := range out.Runs {
		switch {
		case r.Status != "completed":
			out.Conclusion = "pending"
		case out.Conclusion == "pending":
		case r.Conclusion == "failure", r.Conclusion == "cancelled", r.Conclusion == "timed_out", r.Conclusion == "action_required":
			out.Conclusion = "failure"
		}
	}
	return out, nil
}

// Review is one pull request review.
type Review struct {
	ID       int64  `json:"id"`
	User     string `json:"-"`
	State    string `json:"state"`
	CommitID string `json:"commit_id"`
	Body     string `json:"body"`
}

// Reviews lists a pull request's reviews.
func (c *Client) Reviews(ctx context.Context, repo string, n int) ([]Review, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []Review
	err = paginateInto(ctx, c, rp+"/pulls/"+strconv.Itoa(n)+"/reviews?per_page=100", func(r struct {
		Review
		U struct{ Login string } `json:"user"`
	}) error {
		r.Review.User = r.U.Login
		out = append(out, r.Review)
		return nil
	})
	return out, err
}

// File is one changed file of a pull request. PreviousPath is set for a rename.
type File struct {
	Path         string `json:"filename"`
	PreviousPath string `json:"previous_filename"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
}

// PRFiles lists the files a pull request changes.
func (c *Client) PRFiles(ctx context.Context, repo string, n int) ([]File, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []File
	err = paginateInto(ctx, c, rp+"/pulls/"+strconv.Itoa(n)+"/files?per_page=100", func(f File) error {
		out = append(out, f)
		return nil
	})
	return out, err
}

// ListOpenPRs lists open pull requests (REST fields only; Mergeable is not in the list answer).
func (c *Client) ListOpenPRs(ctx context.Context, repo string) ([]PR, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []PR
	err = paginateInto(ctx, c, rp+"/pulls?state=open&per_page=100", func(r restPR) error {
		out = append(out, r.pr())
		return nil
	})
	return out, err
}

// CreateIssueComment comments on an issue or pull request and returns the comment id.
func (c *Client) CreateIssueComment(ctx context.Context, repo string, n int, body string) (int64, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return 0, err
	}
	raw, err := c.write(ctx, "POST", rp+"/issues/"+strconv.Itoa(n)+"/comments", map[string]string{"body": body})
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return 0, errors.New("ghclient: bad comment response")
	}
	return out.ID, nil
}

// enqueueMutation is the way to add a pull request to a merge queue: the
// GraphQL enqueuePullRequest mutation. expectedHeadOid makes GitHub itself
// refuse if the head moved. The merge method is not an argument here: a merge
// queue merges with the method set in its branch ruleset (merge commits for
// this repo's queue).
const enqueueMutation = `mutation($id: ID!, $head: GitObjectID!) {
  enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $head}) {
    mergeQueueEntry { id position state }
  }
}`

// EnqueuePR adds a pull request to the merge queue, refusing when its head
// SHA is not expectHead. The head is read fresh, bypassing the GET memo.
func (c *Client) EnqueuePR(ctx context.Context, repo string, n int, expectHead string) (*MergeQueueEntry, error) {
	p, err := c.restPR(ctx, repo, n, true)
	if err != nil {
		return nil, err
	}
	if p.HeadSHA != expectHead {
		return nil, fmt.Errorf("ghclient: head of %s#%d is %.12s, expected %.12s; not enqueued", repo, n, p.HeadSHA, expectHead)
	}
	data, err := c.graphql(ctx, enqueueMutation, map[string]any{"id": p.NodeID, "head": expectHead})
	if err != nil {
		return nil, err
	}
	var d struct {
		Enqueue struct {
			Entry *MergeQueueEntry `json:"mergeQueueEntry"`
		} `json:"enqueuePullRequest"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, errors.New("ghclient: bad enqueue response")
	}
	return d.Enqueue.Entry, nil
}

// GetBranchSHA is the commit SHA a branch points at.
func (c *Client) GetBranchSHA(ctx context.Context, repo, branch string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	parts := strings.Split(branch, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	raw, _, err := c.get(ctx, rp+"/git/ref/heads/"+strings.Join(parts, "/"), false)
	if err != nil {
		return "", err
	}
	var out struct {
		Object struct{ SHA string } `json:"object"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Object.SHA == "" {
		return "", errors.New("ghclient: bad ref response")
	}
	return out.Object.SHA, nil
}

// RerunFailedJobs re-runs the failed jobs of a workflow run.
func (c *Client) RerunFailedJobs(ctx context.Context, repo string, runID int64) error {
	rp, err := repoPath(repo)
	if err != nil {
		return err
	}
	_, err = c.write(ctx, "POST", rp+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/rerun-failed-jobs", nil)
	return err
}

// WorkflowRun is one workflow run of a commit.
type WorkflowRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunAttempt int    `json:"run_attempt"`
}

// ListRuns lists workflow runs; query is a URL query string such as "head_sha=abc" or "branch=main".
func (c *Client) ListRuns(ctx context.Context, repo, query string) ([]WorkflowRun, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []WorkflowRun
	err = paginateInto(ctx, c, rp+"/actions/runs?per_page=100&"+query, func(r WorkflowRun) error {
		out = append(out, r)
		return nil
	})
	return out, err
}

// RunAttemptJobs lists the jobs of one attempt of a workflow run.
func (c *Client) RunAttemptJobs(ctx context.Context, repo string, runID int64, attempt int) ([]Job, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []Job
	err = paginateInto(ctx, c, rp+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/attempts/"+strconv.Itoa(attempt)+"/jobs?per_page=100", func(j Job) error {
		out = append(out, j)
		return nil
	})
	return out, err
}

// CommitParent is the first parent of a commit.
func (c *Client) CommitParent(ctx context.Context, repo, sha string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	raw, _, err := c.get(ctx, rp+"/commits/"+url.PathEscape(sha), false)
	if err != nil {
		return "", err
	}
	var out struct {
		Parents []struct{ SHA string } `json:"parents"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Parents) == 0 {
		return "", errors.New("ghclient: bad commit response")
	}
	return out.Parents[0].SHA, nil
}

// Job is one job of a workflow run. A job's ID is also its check run's ID.
type Job struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// RunJobs lists the jobs of the latest attempt of a workflow run.
func (c *Client) RunJobs(ctx context.Context, repo string, runID int64) ([]Job, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []Job
	err = paginateInto(ctx, c, rp+"/actions/runs/"+strconv.FormatInt(runID, 10)+"/jobs?filter=latest&per_page=100", func(j Job) error {
		out = append(out, j)
		return nil
	})
	return out, err
}

// JobLog downloads a job's log. GitHub answers with a redirect to the log's storage URL, which the HTTP client follows.
func (c *Client) JobLog(ctx context.Context, repo string, jobID int64) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	raw, _, err := c.get(ctx, rp+"/actions/jobs/"+strconv.FormatInt(jobID, 10)+"/logs", true)
	return string(raw), err
}

// Annotation is one annotation of a check run.
type Annotation struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// CheckRunAnnotations lists a check run's annotations.
func (c *Client) CheckRunAnnotations(ctx context.Context, repo string, checkRunID int64) ([]Annotation, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var out []Annotation
	err = paginateInto(ctx, c, rp+"/check-runs/"+strconv.FormatInt(checkRunID, 10)+"/annotations?per_page=50", func(a Annotation) error {
		out = append(out, a)
		return nil
	})
	return out, err
}

// paginateInto decodes each item of a Paginate walk into T.
func paginateInto[T any](ctx context.Context, c *Client, path string, fn func(T) error) error {
	return c.Paginate(ctx, path, func(raw json.RawMessage) error {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return errors.New("ghclient: bad list item")
		}
		return fn(v)
	})
}
