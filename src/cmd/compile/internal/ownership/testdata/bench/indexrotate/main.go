// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func cell(i int) *int { return new(i) }

func accumulate[T ~int](a, b *T) { *a += *b }

func main() {
	slots := []*int{cell(1), cell(2), cell(3), cell(4), cell(5), cell(6), cell(7), cell(8)}
	for i := range 65536 {
		a := slots[i&3]
		b := slots[4+(i&3)]
		accumulate(a, b)
		slots[4+((i&12)>>2)] = cell(i)
		*a++
	}
	if *slots[0] == 536739859 && *slots[1] == 536793105 && *slots[2] == 536797211 && *slots[3] == 536801311 {
		println("ok")
	}
}
