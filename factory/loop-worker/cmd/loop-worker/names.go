// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import "go.temporal.io/sdk/activity"

func activityName(n string) activity.RegisterOptions { return activity.RegisterOptions{Name: n} }
