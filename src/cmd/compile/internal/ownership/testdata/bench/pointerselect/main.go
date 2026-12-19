// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const exchanges = 100_000

type page [2048]uint64

func update(a, b, reply chan *page) {
	for range exchanges {
		select {
		case p := <-a:
			p[2047]++
			reply <- p
		case q := <-b:
			q[2047]++
			reply <- q
		}
	}
}

func main() {
	a := make(chan *page)
	b := make(chan *page)
	reply := make(chan *page)
	go update(a, b, reply)
	p := new(page)
	for range exchanges {
		select {
		case a <- p:
		case b <- p:
		}
		p = <-reply
	}
	if p[2047] == exchanges {
		println("ok")
	}
}
