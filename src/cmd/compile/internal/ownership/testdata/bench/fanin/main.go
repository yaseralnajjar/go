// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	workers   = 64
	perWorker = 3125
	messages  = workers * perWorker
)

func send(c chan<- int, start int) {
	for i := range perWorker {
		c <- start + i
	}
}

func main() {
	c := make(chan int, 3)
	for i := range workers {
		go send(c, i*perWorker)
	}
	var sum int64
	for range messages {
		v := <-c
		sum += int64(v)
	}
	if sum == messages*(messages-1)/2 {
		println("ok")
	}
}
