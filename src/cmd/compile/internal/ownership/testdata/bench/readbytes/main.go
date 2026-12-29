// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bytes"
	"io"
)

func consume(b []byte) int {
	r := bytes.NewReader(b)
	dst := make([]byte, 192)
	n, err := io.ReadFull(r, dst)
	if n != len(dst) || err != nil || dst[0] != 0 || dst[191] != 191 {
		return 0
	}
	m, e := io.Copy(io.Discard, r)
	if m != 64 || e != nil || r.Len() != 0 {
		return 0
	}
	return n + int(m)
}

func worker(ch chan int) {
	b := make([]byte, 256)
	for i := range b {
		b[i] = byte(i)
	}
	sum := 0
	for range 8192 {
		sum += consume(b)
	}
	ch <- sum
}

func main() {
	a := make(chan int, 1)
	b := make(chan int, 1)
	go worker(a)
	go worker(b)
	x := <-a
	y := <-b
	if x == 2<<20 && x == y {
		println("ok")
	}
}
