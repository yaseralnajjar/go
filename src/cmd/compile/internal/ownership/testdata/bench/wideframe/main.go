// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Keep interior pointers into four large frames live while the stack
// grows. Check a different element on each descent and again on return.
func sum(depth int, parent *int, index int) int {
	if depth <= 0 {
		return *parent
	}
	var frame [1 << 18]int
	i := index & (len(frame) - 1)
	frame[i] = depth
	v := sum(depth-1, &frame[i], index+4093)
	return v + frame[i] + *parent
}

func main() {
	for i := range 16 {
		x := i
		if sum(4, &x, i*8191) != 20+i {
			return
		}
	}
	println("ok")
}
