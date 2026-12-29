// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 14

type packet struct {
	seq  uint64
	data []byte
}

func makePacket() *packet {
	return &packet{data: make([]byte, 8)}
}

func produce(out chan<- *packet) {
	defer close(out)
	for i := range count {
		p := makePacket()
		p.seq = uint64(i)
		p.data[0] = byte(i)
		out <- p
	}
}

func transform(in <-chan *packet, out chan<- []uint64) {
	defer close(out)
	for p := range in {
		s := make([]uint64, 2, 4)
		s[0] = p.seq
		s[1] = uint64(p.data[0])
		out <- s
	}
}

func main() {
	items := make(chan *packet, 2)
	values := make(chan []uint64, 1)
	go produce(items)
	go transform(items, values)
	var total uint64
	for s := range values {
		s = append(s, 1, 2)
		for _, n := range s {
			total += n
		}
	}
	if total == count*(count-1)/2+count*255/2+count*3 {
		println("ok")
	}
}
