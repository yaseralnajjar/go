// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const messages = 200_000

type item struct{ seq int }

func send(ch chan<- *item) {
	for i := range messages {
		p := new(item)
		p.seq = i
		ch <- p
	}
	close(ch)
}

func main() {
	ch := make(chan *item, 32)
	go send(ch)
	count := 0
	for range ch {
		count++
	}
	if count == messages {
		println("ok")
	}
}
