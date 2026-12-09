// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/classify"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// excerptLines is how much of a job log's end the classifier sees and the unclassified record keeps.
const excerptLines = 40

// ClassifyFailedJobs classifies every failed job of a workflow run from its log (read through the
// GitHub client) and annotations. An unknown job is treated as deterministic, and its sample is
// appended to the unclassified record. It issues no reruns.
func (a *A) ClassifyFailedJobs(ctx context.Context, repo string, runID int64) ([]wf.JobClass, error) {
	jobs, err := a.GH.RunJobs(ctx, repo, runID)
	if err != nil {
		return nil, err
	}
	out := []wf.JobClass{}
	for _, j := range jobs {
		if j.Status != "completed" || (j.Conclusion != "failure" && j.Conclusion != "timed_out") {
			continue
		}
		log, err := a.GH.JobLog(ctx, repo, j.ID)
		if err != nil {
			return nil, err
		}
		gha, err := a.GH.CheckRunAnnotations(ctx, repo, j.ID)
		if err != nil {
			return nil, err
		}
		var ann []classify.Annotation
		for _, x := range gha {
			ann = append(ann, classify.Annotation{Path: x.Path, Message: x.Message})
		}
		excerpt := lastLines(log, excerptLines)
		cls, ev := classify.Classify(j.Name, excerpt, ann)
		if cls == classify.Unknown {
			if err := a.recordUnclassified(j.Name, excerpt); err != nil {
				return nil, err
			}
		}
		out = append(out, wf.JobClass{JobID: j.ID, Job: j.Name, Class: string(cls), Rerunnable: cls.Rerunnable(), Rule: ev.Rule, Evidence: ev.Line})
	}
	return out, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// recordUnclassified appends one JSON line to <state dir>/unclassified.jsonl.
func (a *A) recordUnclassified(job, excerpt string) error {
	f, err := os.OpenFile(filepath.Join(a.Cfg.StateDir, "unclassified.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(map[string]string{"at": time.Now().UTC().Format(time.RFC3339), "job": job, "excerpt": excerpt})
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}
