// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const pairs = 1 << 14

type node struct {
	data *int
	next *node
}

func pair(n int) *node {
	return &node{data: new(n), next: &node{data: new(n)}}
}

func produce(out chan<- *int) {
	defer close(out)
	for n := range pairs {
		a := pair(2 * n)
		*a.next.data++
		out <- a.data
		out <- a.next.data
	}
}

func main() {
	c := make(chan *int, 3)
	go produce(c)
	n := 0
	for p := range c {
		if *p != n {
			return
		}
		n++
	}
	if n == 2*pairs {
		println("ok")
	}
}
