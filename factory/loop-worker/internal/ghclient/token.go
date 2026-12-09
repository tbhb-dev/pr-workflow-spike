// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import "context"

// Token returns the current installation token. It is for git over https in a workspace step, passed in
// the environment of the git process; callers must never log it.
func (c *Client) Token(ctx context.Context) (string, error) { return c.auth.Token(ctx) }
