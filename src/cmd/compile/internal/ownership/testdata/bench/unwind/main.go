// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func check(i int) {
	if i&63 == 0 {
		panic("skip")
	}
}

//go:noinline
func step(i int) (out int) {
	defer func() {
		if recover() != nil {
			out = -1
		}
	}()
	check(i)
	return 1
}

func main() {
	const iterations = 1_000_000
	total := 0
	for i := range iterations {
		total += step(i)
	}
	if total == iterations-2*(iterations/64) {
		println("ok")
	}
}
