// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Each activation lends a pointer into its frame to its child. The
// parent uses the value again after its descendants return.
func walk(depth int, parent *int) int {
	if depth <= 0 {
		return *parent
	}
	var buf [128]int
	buf[37] = depth
	v := walk(depth-1, &buf[37])
	return v + buf[37] + *parent
}

func main() {
	const depth = 4096
	for i := range 128 {
		v := i
		if walk(depth, &v) != depth*(depth+1)+i {
			return
		}
	}
	println("ok")
}
