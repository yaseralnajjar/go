// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type item struct{ value int }

//go:noinline
func update(n, rounds int) int {
	var values []*item
	for i := range n {
		p := new(item)
		p.value = i
		values = append(values, p)
	}
	for range rounds {
		for i := range values {
			p := new(item)
			p.value = values[i].value + 1
			values[i] = p
		}
	}
	sum := 0
	for _, v := range values {
		sum += v.value
	}
	return sum
}

func main() {
	const n, rounds = 8192, 8
	if update(n, rounds) == n*(n-1)/2+n*rounds {
		println("ok")
	}
}
