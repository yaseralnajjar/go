// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"io"
	"strings"
)

const block = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func transfer() int {
	r := strings.NewReader(block)
	b := make([]byte, 48)
	n, e := io.ReadFull(r, b)
	if e != nil || n != len(b) || b[0] != '0' || b[47] != 'f' {
		return 0
	}
	m, f := io.Copy(io.Discard, r)
	if f != nil || m != 16 || r.Len() != 0 {
		return 0
	}
	return n + int(m)
}

func read(out chan int) {
	total := 0
	for range 32768 {
		total += transfer()
	}
	out <- total
}

func main() {
	a := make(chan int)
	b := make(chan int, 1)
	go read(a)
	go read(b)
	x := <-a
	y := <-b
	if x == 2<<20 && y == x {
		println("ok")
	}
}
