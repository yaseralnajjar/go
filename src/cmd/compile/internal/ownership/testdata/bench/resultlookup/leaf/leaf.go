// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

//go:noinline
func Lookup(values []uint64, key uint64) (uint64, bool) {
	for _, value := range values {
		if value == key {
			return value, true
		}
	}
	return 0, false
}
