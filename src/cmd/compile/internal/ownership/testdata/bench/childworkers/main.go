// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const parents = 129

func child(c chan int, n int)  { c <- n + parents }
func parent(c chan int, n int) { go child(c, n); c <- n }

func main() {
	c := make(chan int, 32)
	for i := range parents {
		go parent(c, i)
	}
	var seen [parents * 2]bool
	for range 2 * parents {
		i := <-c
		if i < 0 || i >= len(seen) || seen[i] {
			return
		}
		seen[i] = true
	}
	println("ok")
}
