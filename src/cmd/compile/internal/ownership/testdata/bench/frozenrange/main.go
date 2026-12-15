// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// A small private table shared across repeated lookups.
type interval struct {
	lo, hi int
}

var accepted = []interval{
	{'0', '9'}, {'A', 'Z'}, {'a', 'z'}, {'_', '_'},
}

//go:noinline
func valid(b int) bool {
	for _, r := range accepted {
		if r.lo <= b && b <= r.hi {
			return true
		}
	}
	return false
}

func main() {
	n := 0
	for i := range 1 << 20 {
		if valid(i & 255) {
			n++
		}
	}
	if n == 63*(1<<12) {
		println("ok")
	}
}
