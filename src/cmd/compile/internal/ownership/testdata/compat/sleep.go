// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "time"

func roundtrip(in <-chan []byte, out chan<- []byte) {
	b := <-in
	time.Sleep(time.Millisecond)
	if len(b) != 0 {
		b[0]++
	}
	out <- b
}
func main() {
	request := make(chan []byte)
	reply := make(chan []byte)
	go roundtrip(request, reply)
	p := make([]byte, 1, 4)
	p[0] = 41
	request <- p
	time.Sleep(time.Microsecond)
	q := <-reply
	if len(q) == 1 && cap(q) == 4 && q[0] == 42 {
		println("ok")
	}
}
