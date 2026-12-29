// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const messages = 100_000

type record struct {
	index, value int
}

func send(in chan<- *record) {
	for i := range messages {
		p := new(record)
		p.index = i
		in <- p
	}
	close(in)
}

func scale(in <-chan *record, out chan<- *record) {
	for p := range in {
		p.value = p.index * 2
		out <- p
	}
	close(out)
}

func main() {
	in := make(chan *record, 32)
	out := make(chan *record, 32)
	go send(in)
	go scale(in, out)
	n := 0
	for p := range out {
		if p.index != n || p.value != n*2 {
			return
		}
		n++
	}
	if n == messages {
		println("ok")
	}
}
