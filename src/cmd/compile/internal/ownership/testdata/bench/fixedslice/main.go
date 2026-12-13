// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const capacity = 184
const calls = 10000

func factory() []byte { return make([]byte, 1, capacity) }

//go:noinline
func read(s []byte) int {
	n := cap(s)
	for _, v := range s {
		n += int(v)
	}
	return n
}

//go:noinline
func work() int { s := factory(); return read(s) }

//go:noinline
func iterations() int { return calls }

func main() {
	n := iterations()
	total := 0
	for range n {
		total += work()
	}
	if total == capacity*n {
		println("ok")
	}
}
