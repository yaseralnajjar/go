// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/binary"

	"example.org/ownership-compatibility/packet"
	"github.com/cespare/xxhash/v2"
)

func encode(out chan<- []byte) {
	defer close(out)
	for i := range 512 {
		p := packet.Pair(2*i, 2*i+1)
		q := p.Next
		binary.LittleEndian.PutUint64(p.Data, uint64(*p.Sequence))
		p.Data[63] = byte(*p.Sequence)
		out <- p.Data
		binary.LittleEndian.PutUint64(q.Data, uint64(*q.Sequence))
		q.Data[63] = byte(*q.Sequence)
		out <- q.Data
	}
}

func checksum(in <-chan []byte, out chan<- []byte) {
	defer close(out)
	for b := range in {
		sum := xxhash.Sum64(b)
		binary.LittleEndian.PutUint64(b, sum)
		out <- b
	}
}

func main() {
	input := make(chan []byte, 2)
	output := make(chan []byte, 4)
	go checksum(input, output)
	go encode(input)
	var sum uint64
	for b := range output {
		sum = sum*1099511628211 ^ binary.LittleEndian.Uint64(b)
	}
	if sum == 9222196882342992874 {
		println("ok")
	}
}
