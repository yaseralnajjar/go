// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// A full binary tree visits n leaves and n-1 interior nodes.
func leaves(n int, seed int) int {
	if n <= 1 {
		return seed
	}
	return leaves(n/2, seed+1) + leaves(n>>1, seed+2)
}

func main() {
	const depth = 20
	if leaves(1<<depth, 1) == (1+3*depth/2)<<depth {
		println("ok")
	}
}
