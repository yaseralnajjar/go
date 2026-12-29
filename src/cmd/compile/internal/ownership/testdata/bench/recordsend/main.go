// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 16384

type item struct {
	seq  int
	data []byte
}

func newItem(i int) *item {
	return &item{seq: i, data: make([]byte, 2, 4)}
}

type sink interface {
	count(int, []byte) int
}

type offset int

func (n offset) count(i int, b []byte) int {
	if len(b) != 5 || b[0] != byte(i) || b[1] != 0 || b[2] != 2 || b[3] != 3 || b[4] != 4 {
		return -1
	}
	return i + int(n)
}

func consume(in <-chan *item, out chan<- int) {
	var s sink = offset(1)
	total := 0
	for p := range in {
		p.data = append(p.data, 2, 3)
		p.data = append(p.data, 4)
		total += s.count(p.seq, p.data)
	}
	out <- total
}

func main() {
	in := make(chan *item, 64)
	out := make(chan int)
	for range 4 {
		go consume(in, out)
	}
	for i := range count {
		p := newItem(i)
		p.data[0] = byte(i)
		in <- p
	}
	close(in)
	n := 0
	for range 4 {
		n += <-out
	}
	if n == count*(count+1)/2 {
		println("ok")
	}
}
