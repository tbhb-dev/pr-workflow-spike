// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package policy

import (
	"fmt"
	"math"
)

// reader reads typed values from a JSON-shaped input map. A missing key is the zero value; a key of the wrong
// type is an error, reported once through err.
type reader struct {
	m   map[string]any
	err error
}

func (r *reader) fail(key, want string, v any) {
	if r.err == nil {
		r.err = fmt.Errorf("input %q must be %s, got %T", key, want, v)
	}
}

func (r *reader) str(key string) string {
	v, ok := r.m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		r.fail(key, "a string", v)
	}
	return s
}

func (r *reader) boolean(key string) bool {
	v, ok := r.m[key]
	if !ok || v == nil {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		r.fail(key, "a boolean", v)
	}
	return b
}

func (r *reader) float(key string) float64 {
	v, ok := r.m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	r.fail(key, "a number", v)
	return 0
}

// count is a non-negative whole number.
func (r *reader) count(key string) int64 {
	f := r.float(key)
	if f < 0 || f != math.Trunc(f) || f > 1<<53 {
		r.fail(key, "a non-negative whole number", f)
		return 0
	}
	return int64(f)
}

func (r *reader) strs(key string) []string {
	v, ok := r.m[key]
	if !ok || v == nil {
		return nil
	}
	var out []string
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		for _, e := range l {
			s, ok := e.(string)
			if !ok {
				r.fail(key, "a list of strings", e)
				return nil
			}
			out = append(out, s)
		}
		return out
	}
	r.fail(key, "a list of strings", v)
	return nil
}
