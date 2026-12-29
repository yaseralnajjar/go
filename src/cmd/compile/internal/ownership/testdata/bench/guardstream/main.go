// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const count = 1 << 15

type item struct {
	index int
	check int
}

func send(out chan<- *item) {
	for i := range count {
		p := new(item)
		p.index = i
		p.check = ^i
		out <- p
	}
	close(out)
}

// The final receive must skip both field reads. A close before the last
// record or a duplicate index also fails the result check.
func main() {
	c := make(chan *item, 16)
	go send(c)
	total := 0
	for i := range count + 1 {
		p, ok := <-c
		if !ok || p.index != i || p.check != ^i {
			if !ok && i == count && total == count*(count-1)/2 {
				println("ok")
			}
			return
		}
		total += p.index
	}
}
