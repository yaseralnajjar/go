// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const rounds = 1 << 18

//go:noinline
func add(s []int, delta int) {
	if len(s) > 0 {
		s[0] += delta
	}
}

func main() {
	a := make([]int, 8193)
	b := make([]int, 10241)
	// Only one borrower is live at a time. Keep the buffers and both
	// selectors outside the loop to exercise the borrow on every backedge.
	var p []int
	var q []int
	for i := range rounds {
		if i%2 == 0 {
			p = a
		} else {
			p = b
		}
		add(p, 1)
		if i%4 == 0 {
			q = b
		} else {
			q = a
		}
		add(q, 2)
	}
	if a[0] == 2*rounds && b[0] == rounds {
		println("ok")
	}
}
