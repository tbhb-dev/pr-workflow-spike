// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package textwrite

import "context"

// Target, Patch and Sealed stand in for factory/content's ref, edit and write types.
type (
	Target string
	Patch  struct{ Body string }
	Sealed struct{ Digest string }
)

// Writer is the one path for text a workflow writes to GitHub. A refusal is non-retryable.
type Writer interface {
	Write(ctx context.Context, target Target, patch Patch) (Sealed, error)
}
