// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
)

func collect(it client.HistoryEventIterator) (*historypb.History, error) {
	h := &historypb.History{}
	for it.HasNext() {
		e, err := it.Next()
		if err != nil {
			return nil, err
		}
		h.Events = append(h.Events, e)
	}
	return h, nil
}
