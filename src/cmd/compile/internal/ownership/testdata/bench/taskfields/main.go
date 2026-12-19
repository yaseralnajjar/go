// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

type transform struct {
	scale  int
	data   [2048]int
	offset int
}

//go:noinline
func parameters(scale, offset int) *transform {
	p := new(transform)
	p.scale = scale
	p.offset = offset
	return p
}

func main() {
	const tasks = 4097
	var wg sync.WaitGroup
	var result [tasks]int
	p := parameters(17, 1)
	for i := range tasks {
		wg.Go(func() { result[i] = p.scale*i + p.offset })
	}
	wg.Wait()
	p.scale++
	for i, v := range result {
		if v != 17*i+1 {
			return
		}
	}
	if p.scale == 18 {
		println("ok")
	}
}
