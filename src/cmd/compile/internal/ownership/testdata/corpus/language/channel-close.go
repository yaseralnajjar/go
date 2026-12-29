// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func w(c chan int) { c <- 7; close(c) }
func main() {
	c := make(chan int)
	go w(c)
	n := 0
	for v := range c {
		n += v
	}
	if n == 7 {
		println("ok")
	}
}
