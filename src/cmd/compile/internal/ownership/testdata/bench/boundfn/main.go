// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func counter(s string, p *int, step int) func(int) int {
	return func(i int) int {
		step++
		*p += len(s) + i
		return *p + step
	}
}

func run(n int) bool {
	p := new(int)
	next := counter("go", p, n)
	return next(1) == n+4 && next(2) == n+9 && next(3) == n+15 && *p == 12
}

func worker(out chan int) {
	total := 0
	for i := range 1 << 17 {
		if run(i) {
			total++
		}
	}
	out <- total
}

func main() {
	a := make(chan int, 1)
	b := make(chan int, 1)
	go worker(a)
	go worker(b)
	x := <-a
	y := <-b
	if x == 1<<17 && x == y {
		println("ok")
	}
}
