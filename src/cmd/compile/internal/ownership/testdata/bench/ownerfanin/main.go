// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	workers   = 64
	perWorker = 2048
	messages  = workers * perWorker
)

func send[T ~int](c chan<- *T, start T) {
	for i := range perWorker {
		p := new(T)
		*p = start + T(i)
		c <- p
	}
}

func main() {
	c := make(chan *int)
	go send(c, 0)
	for i := range workers - 1 {
		go func() {
			for j := range perWorker {
				p := new(int)
				*p = (i+1)*perWorker + j
				c <- p
			}
		}()
	}
	a := make([]*int, 0, workers)
	for range workers {
		a = append(a, new(int))
	}
	var sum int64
	for range perWorker {
		for i := range a {
			a[i] = <-c
			sum += int64(*a[i])
		}
	}
	if sum == messages*(messages-1)/2 {
		println("ok")
	}
}
