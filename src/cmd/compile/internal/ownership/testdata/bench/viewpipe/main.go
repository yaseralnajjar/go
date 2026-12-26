// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type packet struct {
	seq  int
	data []byte
}

func newPacket() *packet {
	return &packet{data: make([]byte, 4094, 4096)}
}

func fill(b []byte, i int) int {
	if len(b) != 4094 || cap(b) != 4096 {
		return -1
	}
	for j := range b {
		b[j] = byte(i + j)
	}
	return i
}

func worker(in <-chan *packet, out chan<- int) {
	total := 0
	for p := range in {
		p.data = append(p.data, byte(p.seq+4094), byte(p.seq+4095))
		for _, v := range p.data {
			total += int(v)
		}
	}
	out <- total
}

func main() {
	const count = 1 << 14
	in := make(chan *packet, 4)
	out := make(chan int)
	for range 2 {
		go worker(in, out)
	}
	for i := range count {
		p := newPacket()
		data := p.data
		p.seq = fill(data, i)
		in <- p
	}
	close(in)
	x := <-out
	y := <-out
	// Every packet holds sixteen complete byte cycles.
	if x+y == count*16*255*128 {
		println("ok")
	}
}
