// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package factoryapi

import (
	"context"

	"go.tbhb.dev/tbhbdev/factory/workflows/internal/contracts"
	"go.tbhb.dev/tbhbdev/factory/workflows/internal/ids"
	"go.tbhb.dev/tbhbdev/factory/workflows/internal/ownership"
)

// Edges are an issue's graph edges.
type Edges struct{ Parent, Children, Blocks, BlockedBy []ids.IssueRef }

// IssueRecord is the factory's record of an issue.
type IssueRecord struct{ Ref ids.IssueRef }

// ApprovalRequest files an ask in the operator session's approvals inbox.
type ApprovalRequest struct{ Action, Resource, Digest string }

// Activities run on the workflows-api queue.
type Activities interface {
	ownership.Activities

	ReadEdges(ctx context.Context, issue ids.IssueRef) (Edges, error)
	WriteEdges(ctx context.Context, issue ids.IssueRef, e Edges, changeID string) error
	ReadDependents(ctx context.Context, issue ids.IssueRef) ([]ids.IssueRef, error)
	ReadIssueRecord(ctx context.Context, issue ids.IssueRef) (IssueRecord, bool, error)
	AllocateBuild(ctx context.Context, issue ids.IssueRef, reason, trigger string) (int, error)
	RecordBuildResult(ctx context.Context, issue ids.IssueRef, k int, r contracts.BuildResult) error
	RequestApproval(ctx context.Context, r ApprovalRequest) (string, error)
}
