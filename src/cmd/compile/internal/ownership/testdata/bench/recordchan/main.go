// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Fill one word with four independently checked fields. Every value of
// Seq crosses the queue, including values with all high bits set.
type event struct {
	Seq   uint16
	Delta int8
	Last  bool
	Total uint32
}

const count = 1 << 16

func produce(c chan<- event) {
	var sum uint32
	for i := range count {
		sum += uint32(i)
		c <- event{uint16(i), int8(i), i == count-1, sum}
	}
	close(c)
}

func main() {
	c := make(chan event, 4)
	go produce(c)
	n := 0
	for e := range c {
		if int(e.Seq) != n || e.Delta != int8(n) || e.Last != (n == count-1) || e.Total != uint32(n*(n+1)/2) {
			return
		}
		n++
	}
	if n == count {
		println("ok")
	}
}
