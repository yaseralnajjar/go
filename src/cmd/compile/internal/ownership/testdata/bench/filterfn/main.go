// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

func compact(data []int, skip int) bool {
	for i := range data {
		data[i] = i / 4
	}
	keep := slices.DeleteFunc(data, func(v int) bool { return v == skip })
	unique := slices.CompactFunc(keep, func(a, b int) bool { return a == b })
	if len(unique) != 63 {
		return false
	}
	for i, v := range unique {
		want := i
		if i >= skip {
			want++
		}
		if v != want {
			return false
		}
	}
	return true
}

func worker(c chan int) {
	data := make([]int, 256)
	n := 0
	for i := range 1 << 13 {
		if compact(data, i&63) {
			n++
		}
	}
	c <- n
}

func main() {
	a := make(chan int, 1)
	b := make(chan int, 1)
	go worker(a)
	go worker(b)
	x := <-a
	y := <-b
	if x == 1<<13 && x == y {
		println("ok")
	}
}
