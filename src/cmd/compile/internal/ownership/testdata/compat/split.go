// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/ownership-compatibility/selection"

type Amount int16

func main() {
	a, b := new(Amount(0)), new(Amount(0))
	selection.Split(a, b, []Amount{1, 2, 3, 4, 5})
	x, y := new(uint8(10)), new(uint8(3))
	selection.Split(x, y, []uint8{255, 254, 2})
	if *a == 9 && *b == 6 && *x == 11 && *y == 1 {
		println("ok")
	}
}
