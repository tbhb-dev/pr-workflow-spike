// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package github

import (
	"context"

	"go.tbhb.dev/tbhbdev/factory/workflows/internal/ids"
)

// IssueRef and PRRef let the entities' activities name refs without importing internal/ids.
type (
	IssueRef = ids.IssueRef
	PRRef    = ids.PRRef
)

// IssueSnapshot is the cached read of an issue.
type IssueSnapshot struct {
	Ref  ids.IssueRef
	ETag string
	Body string
}

// PRSnapshot is the cached read of a PR.
type PRSnapshot struct {
	Ref  ids.PRRef
	ETag string
	Head string
}

// Write is the common part of every write: an idempotency key and the version it expects, such as the head commit.
type Write struct{ Key, Version string }

// Activities run on the workflows-github queue.
type Activities interface {
	ReadIssue(ctx context.Context, ref ids.IssueRef) (IssueSnapshot, error)
	ReadPR(ctx context.Context, ref ids.PRRef) (PRSnapshot, error)
	ReadSubIssues(ctx context.Context, ref ids.IssueRef) ([]ids.IssueRef, error)
	ReadDependencies(ctx context.Context, ref ids.IssueRef) ([]ids.IssueRef, error)
	ReadLinkedPRs(ctx context.Context, ref ids.IssueRef) ([]ids.PRRef, error)

	SetIssueStatus(ctx context.Context, w Write, ref ids.IssueRef, status string) error
	SetReadiness(ctx context.Context, w Write, ref ids.IssueRef, ready bool) error
	CommentOnIssue(ctx context.Context, w Write, ref ids.IssueRef, body string) error
	CreateIssue(ctx context.Context, w Write, repo, title, body string) (ids.IssueRef, error)
	CreateSubIssues(ctx context.Context, w Write, parent ids.IssueRef, titles []string) ([]ids.IssueRef, error)
	CloseIssue(ctx context.Context, w Write, ref ids.IssueRef) error
	ReopenIssue(ctx context.Context, w Write, ref ids.IssueRef) error
	ClosePR(ctx context.Context, w Write, ref ids.PRRef) error
	RerunChecks(ctx context.Context, w Write, ref ids.PRRef) error
}
