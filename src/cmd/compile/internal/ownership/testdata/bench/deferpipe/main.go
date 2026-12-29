// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 15

func produce(out chan<- *int) {
	defer close(out)
	for i := range count {
		p := new(i)
		out <- p
	}
}

func main() {
	out := make(chan *int, 4)
	go produce(out)
	n := 0
	for p := range out {
		if *p != n {
			return
		}
		n++
	}
	if n == count {
		println("ok")
	}
}
