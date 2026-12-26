// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 15

func produce(out chan<- []uint64) {
	defer close(out)
	for i := range count {
		s := make([]uint64, 2, 4)
		s[0] = uint64(i)
		s[1] = uint64(i + 1)
		out <- s
	}
}

func advance(in <-chan []uint64, out chan<- []uint64) {
	defer close(out)
	for s := range in {
		s[0]++
		s[1]++
		out <- s
	}
}

func main() {
	a := make(chan []uint64, 1)
	b := make(chan []uint64, 2)
	c := make(chan []uint64, 3)
	go advance(b, c)
	go advance(a, b)
	go produce(a)
	n := 0
	for s := range c {
		if len(s) != 2 || cap(s) != 4 || s[0] != uint64(n+2) || s[1] != uint64(n+3) {
			return
		}
		n++
	}
	if n == count {
		println("ok")
	}
}
