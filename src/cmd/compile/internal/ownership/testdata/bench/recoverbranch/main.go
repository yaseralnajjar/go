// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func inner(mask int) (x, y int) {
	x, y = 3, 4
	if mask&1 != 0 {
		defer func() {
			if recover() != nil {
				x += 10
			} else {
				y += 10
			}
		}()
	}
	if mask&2 != 0 {
		defer func() {
			if recover() != nil {
				y += 20
			}
		}()
	}
	if mask&4 != 0 {
		panic(7)
	}
	return
}

func outer(mask int) (result int) {
	x, y := 1, 2
	defer func() {
		if recover() != nil {
			result = 100*x + y
		}
	}()
	x, y = inner(mask)
	return 100*x + y
}

func main() {
	const rounds = 1 << 19
	sum := 0
	for i := range rounds {
		sum += outer(i)
	}
	if sum == 3300*(rounds/8) {
		println("ok")
	}
}
