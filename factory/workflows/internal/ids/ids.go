// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ids

import (
	"fmt"
)

// IssueRef and PRRef name an issue or PR.
type (
	IssueRef struct {
		Owner, Repo string
		N           int
	}
	PRRef IssueRef
)

// Issue returns the ID of an issue workflow.
func Issue(owner, repo string, n int) string { return fmt.Sprintf("issue/%s/%s/%d", owner, repo, n) }

// Build returns the ID of a build workflow.
func Build(owner, repo string, issue, k int) string {
	return fmt.Sprintf("build/%s/%s/%d/%d", owner, repo, issue, k)
}

// PR returns the ID of a PR workflow.
func PR(owner, repo string, n int) string { return fmt.Sprintf("pr/%s/%s/%d", owner, repo, n) }

// BuildBranch returns the branch of one part of a build, as build/<issue>-<k>-<part>.
func BuildBranch(issue, k int, part string) string {
	return fmt.Sprintf("build/%d-%d-%s", issue, k, part)
}

// ParseBuildBranch is the inverse of BuildBranch. It is a stub until the branch format is settled.
func ParseBuildBranch(ref string) (issue, k int, part string, ok bool) { return 0, 0, "", false }
