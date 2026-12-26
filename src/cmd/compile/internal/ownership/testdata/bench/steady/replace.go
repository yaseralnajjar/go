// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build ignore

package main

//go:noinline
func cell(n int) *int { return new(n) }

func main() {
	p := cell(0)
	for i := range batches {
		for range operations {
			p = cell(*p + 1)
		}
		if *p != (i+1)*operations {
			return
		}
		checkpoint()
	}
}
