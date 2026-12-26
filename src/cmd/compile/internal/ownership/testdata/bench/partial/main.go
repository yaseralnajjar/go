// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

var total int

func cell(n int) *int { return new(n) }

func commit(i, j int) {
	var slots [3]*int
	p := cell(1)
	q := cell(2)
	defer func() {
		if recover() != nil {
			total += 8
		}
		if slots[0] != nil {
			total += 16
		}
		total += *p + *q
	}()
	slots[i], p, slots[j], q = cell(3), cell(4), cell(5), cell(6)
}

func main() {
	const rounds = 1 << 12
	for range rounds {
		for i := range 4 {
			for j := range 4 {
				commit(i, j)
			}
		}
	}
	// Per round four stores fail at i, three fail at j and nine
	// succeed. Six assignments write slot zero at least once.
	if total == rounds*(4*11+3*14+9*10+6*16) {
		println("ok")
	}
}
