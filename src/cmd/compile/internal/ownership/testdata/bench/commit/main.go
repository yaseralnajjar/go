// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(i int) *int {
	p := new(int)
	*p = i
	return p
}

//go:noinline
func adjust(i int) int {
	return 240 / (i & 15)
}

func update(i int) (result int) {
	result = -1
	defer func() {
		if recover() != nil {
			result++
		}
	}()
	p := cell(i)
	p, result = cell(*p+1), adjust(i)
	return *p + result
}

func main() {
	const n = 1 << 18
	var sum int
	for i := range n {
		sum += update(i)
	}
	if sum == 32225509376 {
		println("ok")
	}
}
