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

func check(i int) {
	m := make(map[int]int)
	m[7] = i
	p := cell(i)
	if *p&1 == 0 {
		panic(m[7])
	}
}

func work(i int) (out int) {
	p := cell(i)
	p = cell(*p + 1)
	var s []int
	for j := range 16 {
		s = append(s, *p+j)
	}
	defer func() {
		if recover() != nil {
			out++
		}
	}()
	out = *p
	check(i)
	return out + len(s)
}

func main() {
	const n = 100_000
	sum := 0
	for i := range n {
		sum += work(i)
	}
	// Half the calls recover and add one. The others add the slice length.
	if sum == n*(n+1)/2+(n/2)*17 {
		println("ok")
	}
}
