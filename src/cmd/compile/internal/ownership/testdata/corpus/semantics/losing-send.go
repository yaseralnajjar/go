// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}

func observe(n *int, p *int) *int {
	*n++
	return p
}

func main() {
	c := make(chan *int, 1)
	p := cell(1)
	var disabled chan *int
	n := 0
	select {
	case disabled <- observe(&n, p):
	case c <- observe(&n, cell(2)):
		if n == 2 && *p == 1 && *<-c == 2 {
			println("ok")
		}
	}
}
