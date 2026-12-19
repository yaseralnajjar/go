// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 15

type reading struct {
	seq   int
	value int
}

func produce(out chan<- *reading) {
	for i := range count {
		p := new(reading)
		p.seq = i
		p.value = i + 1
		out <- p
	}
	close(out)
}

// The copy of the field pointer keeps only value borrowed. The even
// path reads through both names. Only the odd path writes the field.
//
//go:noinline
func consume(p *reading, even bool) int {
	q := p
	r := &q.value
	s := r
	p.seq++
	if even {
		return p.value + *s
	}
	*s += 2
	return p.value
}

func main() {
	c := make(chan *reading, 16)
	go produce(c)
	sum := 0
	for i := range count + 1 {
		p, ok := <-c
		if !(ok && p.seq == i) || p.value != i+1 {
			const half = count / 2
			if !ok && i == count && sum == 3*half*(half+1) {
				println("ok")
			}
			return
		}
		sum += consume(p, i&1 == 0)
		if p.seq != i+1 || p.value != i+1+2*(i&1) {
			return
		}
	}
}
