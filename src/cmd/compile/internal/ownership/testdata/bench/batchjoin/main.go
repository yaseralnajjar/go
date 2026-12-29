// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

const rounds = 1 << 16

//go:noinline
func size() int { return 48 }

func work(seed int) int {
	x := seed
	for range rounds {
		x = x*33 + 1
	}
	return x
}

func main() {
	var wg sync.WaitGroup
	var a, b, c, d [64]int
	n := size()
	if n < 0 || n > 64 {
		return
	}
	for i := range n {
		wg.Go(func() { a[i] = work(i) })
	}
	wg.Wait()
	for i := range n {
		wg.Go(func() { b[i] = work(i + 1) })
	}
	wg.Wait()
	for i := range n {
		wg.Go(func() { c[i] = work(i + 2) })
	}
	wg.Wait()
	for i := range n {
		wg.Go(func() { d[i] = work(i + 3) })
	}
	wg.Wait()
	if n != 48 || a[0] != work(0) || d[47] != work(50) {
		return
	}
	for i := range 47 {
		if a[i+1] != b[i] || b[i+1] != c[i] || c[i+1] != d[i] {
			return
		}
	}
	println("ok")
}
