// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const jobs = 50_000

type page [512]uint64

func work(c chan *page) {
	for range jobs {
		p := <-c
		p[511] += p[0]
		c <- p
	}
}

func main() {
	c := make(chan *page)
	go work(c)
	var sum uint64
	for i := range jobs {
		p := new(page)
		p[0] = uint64(i)
		p[511] = 1
		c <- p
		q := <-c
		sum += q[511]
	}
	if sum == jobs*(jobs+1)/2 {
		println("ok")
	}
}
