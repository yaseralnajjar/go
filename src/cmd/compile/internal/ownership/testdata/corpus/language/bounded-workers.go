// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func w(c chan int, i int) { c <- i }
func main() {
	c := make(chan int, 2)
	for i := range 4 {
		go w(c, i)
	}
	s := 0
	for range 4 {
		s += <-c
	}
	if s == 6 {
		println("ok")
	}
}
