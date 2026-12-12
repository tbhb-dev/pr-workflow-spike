// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package contracts

// Task queues. Only the worker main registers on them.
const (
	QueueWorkflows = "workflows"
	QueueAPI       = "workflows-api"
	QueueGitHub    = "workflows-github"
	QueueRuns      = "workflows-runs"
	QueueChecks    = "workflows-checks"
	QueuePolicy    = "workflows-policy"
	QueueStart     = "workflows-start"
	QueueEvents    = "workflows-events"
)
