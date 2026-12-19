// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func update(i int) int {
	m := make(map[bool]int)
	key := i&1 != 0
	m[key] = i & 7
	m[!key]++
	delete(m, key)
	value, ok := m[!key]
	if ok {
		return value + len(m)
	}
	return 0
}

func main() {
	sum := 0
	for i := range 1_000_000 {
		sum += update(i)
	}
	if sum == 2_000_000 {
		println("ok")
	}
}
