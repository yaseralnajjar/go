// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type row struct {
	id    int
	value *int
}

//go:noinline
func cell(i int) *int {
	p := new(int)
	*p = i
	return p
}

func main() {
	var sum int
	for i := range 1 << 14 {
		base := 8 * i
		a := [3]row{{0, cell(base)}, {1, cell(base + 1)}, {2, cell(base + 2)}}
		a[0], a[1], a[2] = a[2], a[0], a[1]
		middle := a[2]
		if a[0].id != 2 || a[1].id != 0 || middle.id != 1 {
			return
		}
		values := []*int{2: a[0].value, 0: a[1].value, middle.value}
		values = append(values, cell(base+3), cell(base+4), cell(base+5), cell(base+6), cell(base+7))
		for j, p := range values {
			if *p != base+j {
				return
			}
			sum += *p
		}
	}
	const n = 1 << 17
	if sum == n*(n-1)/2 {
		println("ok")
	}
}
