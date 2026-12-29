// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const messages = 1 << 18

func send(c chan<- *int, idle chan int) {
	for i := range messages {
		p := new(int)
		*p = i
		c <- p
	}
	close(c)
}

func size() uint16 { return 1025 }

func main() {
	jobs := make(chan *int, size())
	idle := make(chan int)
	go send(jobs, idle)
	sum, n := 0, 0
	for range messages + 1 {
		select {
		case p, ok := <-jobs:
			if !ok {
				if n == messages && sum == messages*(messages-1)/2 {
					println("ok")
				}
				return
			}
			sum += *p
			n++
		case <-idle:
			return
		}
	}
}
