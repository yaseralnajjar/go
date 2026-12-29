// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// A chain of independent launches hands one owned result to main.
// A parent can retire before any of its descendants has run.
func leaf(out chan<- *int, i int) {
	p := new(int)
	*p = i
	out <- p
}

func third(out chan<- *int, i int)  { go leaf(out, i) }
func second(out chan<- *int, i int) { go third(out, i) }
func first(out chan<- *int, i int)  { go second(out, i) }

func main() {
	const n = 257
	c := make(chan *int, 8)
	for i := range n {
		go first(c, i)
	}
	var seen [n]bool
	for range n {
		p := <-c
		i := *p
		if i < 0 || i >= n || seen[i] {
			return
		}
		seen[i] = true
	}
	println("ok")
}
