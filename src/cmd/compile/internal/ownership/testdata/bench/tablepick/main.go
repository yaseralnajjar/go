// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(x int) *int { return new(x) }

func update(i int) int {
	start := 8 * i
	m := make(map[int]*int)
	m[0] = cell(start)
	m[1] = cell(start + 2)
	p := m[0]
	if i&1 != 0 {
		p = m[1]
	}
	*p++
	sum := *m[0] + *m[1]
	delete(m, 0)
	m[0] = cell(start + 4)
	p = m[0]
	*p++
	m[1] = cell(start + 6)
	sum += *p + *m[1]
	clear(m)
	return sum
}

func main() {
	for i := range 1 << 14 {
		if update(i) != 32*i+14 {
			return
		}
	}
	println("ok")
}
