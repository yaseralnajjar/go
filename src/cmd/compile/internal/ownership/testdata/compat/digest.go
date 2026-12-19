// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"encoding/binary"

	"github.com/cespare/xxhash/v2"
)

func encode(out chan<- []byte) {
	defer close(out)
	for i := range 1024 {
		b := make([]byte, 64)
		binary.LittleEndian.PutUint64(b, uint64(i))
		b[63] = byte(i)
		out <- b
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
