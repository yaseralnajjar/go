// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func read(s []int, i int) int {
	return s[i]
}

//go:noinline
func lookup(s []int, i int) (value int) {
	defer func() {
		if recover() != nil {
			value = -1
		}
	}()
	return read(s, i)
}

func main() {
	const iterations = 1 << 22
	var a [1023]int
	for i := range a {
		a[i] = i
	}
	total := 0
	for i := range iterations {
		total += lookup(a[:], i&1023)
	}
	if total == (iterations/1024)*(1022*1023/2-1) {
		println("ok")
	}
}
