// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io"

type stream int

func (stream) Read(p []byte) (int, error) {
	return copy(p, "0123456789abcdef"), nil
}

var config struct {
	first, last byte
}

func init() {
	config.first = '0'
	config.last = 'f'
}

const rounds = 1 << 16

func read(done chan int) {
	buf := make([]byte, 128)
	total := 0
	for range rounds {
		n, err := io.ReadFull(stream(0), buf)
		if err == nil && n == len(buf) && buf[0] == config.first && buf[127] == config.last {
			total += n
		}
	}
	done <- total
}

func main() {
	a := make(chan int)
	b := make(chan int, 1)
	go read(a)
	go read(b)
	x := <-a
	y := <-b
	if x == 128*rounds && y == 128*rounds {
		println("ok")
	}
}
