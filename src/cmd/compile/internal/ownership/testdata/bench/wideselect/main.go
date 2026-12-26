// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const perChannel = 16384

func send(c chan<- int, value int) {
	for range perChannel {
		c <- value
	}
}

func main() {
	a := make(chan int, 8)
	b := make(chan int, 8)
	c := make(chan int, 8)
	d := make(chan int, 8)
	e := make(chan int, 8)
	f := make(chan int, 8)
	go send(a, 1)
	go send(b, 2)
	go send(c, 3)
	go send(d, 4)
	go send(e, 5)
	go send(f, 6)
	sum := 0
	for range 6 * perChannel {
		select {
		case x := <-a:
			sum += x
		case x := <-b:
			sum += x
		case x := <-c:
			sum += x
		case x := <-d:
			sum += x
		case x := <-e:
			sum += x
		case x := <-f:
			sum += x
		}
	}
	if sum == 21*perChannel {
		println("ok")
	}
}
