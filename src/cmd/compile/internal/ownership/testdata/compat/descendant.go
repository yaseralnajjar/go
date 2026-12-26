// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func leaf(c chan int, i int) {
	a := []string{"go", "lang", "compiler"}
	s := strings.Join(a, "-")
	c <- i + len(s)
}

func next(c chan int, i int)  { go leaf(c, i) }
func start(c chan int, i int) { go next(c, i) }
func main() {
	c := make(chan int)
	go start(c, 26)
	n := <-c
	if n == 42 {
		println("ok")
	}
}
