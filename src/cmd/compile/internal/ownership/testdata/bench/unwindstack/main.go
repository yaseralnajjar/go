// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Each input crosses 32 recursive edges. A zero divisor unwinds all
// the frames without committing a partial result to the caller.
func walk(depth, divisor int) int {
	if depth <= 0 {
		return 10 / divisor
	}
	v := walk(depth-1, divisor)
	return v + 1
}

func step(divisor int) (result int) {
	defer func() {
		if recover() != nil {
			result = -1
		}
	}()
	return walk(32, divisor)
}

func main() {
	const count = 1 << 16
	total := 0
	for i := range count {
		d := 1
		if i&15 == 0 {
			d = 0
		}
		total += step(d)
	}
	if total == 42*(count-count/16)-count/16 {
		println("ok")
	}
}
