// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type counter struct {
	total  int
	stride int
	next   *counter
}

//go:noinline
func (c *counter) advance(delta *int) {
	c.total += *delta
}

func main() {
	const steps = 1_000_000
	c := counter{stride: 3}
	for range steps {
		c.advance(&c.stride)
	}
	if c.total == 3*steps {
		println("ok")
	}
}
