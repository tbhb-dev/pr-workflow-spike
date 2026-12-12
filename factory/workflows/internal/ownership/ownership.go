// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ownership

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
)

// Owner is who drives an entity.
type Owner string

const (
	Workflow Owner = "workflow"
	Loop     Owner = "loop"
)

// Record is the stored owner of a key, with its version.
type Record struct {
	Key     string
	Owner   Owner
	Version int
}

// Bucket maps a key to 0..99 for the canary.
func Bucket(key string) int {
	sum := sha256.Sum256([]byte(key))
	return int(binary.BigEndian.Uint64(sum[:8]) % 100)
}

// Activities call the factory API. RecordOwnership is create-only. TransferOwnership is the only change.
type Activities interface {
	ReadOwnership(ctx context.Context, key string) (Record, bool, error)
	RecordOwnership(ctx context.Context, r Record) (Record, error)
	TransferOwnership(ctx context.Context, key string, from Owner, version int, to Owner) (Record, error)
}
