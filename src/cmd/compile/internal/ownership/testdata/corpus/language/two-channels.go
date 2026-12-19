// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func w(a, b chan int) { v := <-a; b <- v }
func main() {
	a := make(chan int)
	b := make(chan int)
	go w(a, b)
	a <- 7
	v := <-b
	if v == 7 {
		println("ok")
	}
}
