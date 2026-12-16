// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "os"

//go:noinline
func lengths(words []string) int {
	n := 0
	for _, s := range words {
		n += len(s)
	}
	return n
}

func main() {
	if len(os.Args) > 0 {
		const count = 1 << 21
		args := os.Args[:]
		total := 0
		for range count {
			total += lengths(args[:1])
		}
		if total == count*len(os.Args[0]) {
			println("ok")
		}
	}
}
