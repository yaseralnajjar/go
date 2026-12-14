// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/packetpipe/leaf"

type sink interface {
	checksum([]byte) int
}

type sum int

func (s sum) checksum(b []byte) int {
	n := int(s)
	for _, v := range b {
		n += int(v)
	}
	return n
}

func consume(in <-chan *leaf.Message, out chan<- int) {
	var dst sink = sum(0)
	total := 0
	for m := range in {
		m.Data = append(m.Data, byte(m.Sequence>>16), 0)
		m.Data = append(m.Data, 1)
		total += dst.checksum(m.Data)
	}
	out <- total
}

func sequence(b []byte) int {
	if len(b) < 3 {
		panic("short message")
	}
	return int(b[2])
}

func construct() {
	m := leaf.New()
	m.Sequence = sequence(m.Data)
}

func recoverShort() (caught bool) {
	defer func() {
		if recover() != nil {
			caught = true
		}
	}()
	construct()
	return
}

func main() {
	const count = 1 << 18
	in := make(chan *leaf.Message, 64)
	out := make(chan int)
	for range 2 {
		go consume(in, out)
	}
	for i := range count {
		if i == count/2 && !recoverShort() {
			println("missing recovery")
			return
		}
		m := leaf.New()
		m.Sequence = i
		m.Data[0] = byte(i)
		m.Data[1] = byte(i >> 8)
		in <- m
	}
	close(in)
	a := <-out
	b := <-out
	// Two complete byte cycles, a two-bit cycle and a unit trailer.
	if a+b == count*255+count*3/2+count {
		println("ok")
	}
}
