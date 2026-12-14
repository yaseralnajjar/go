// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/divmod/leaf"

func step(n, d int) (v int) {
	defer func() {
		if recover() != nil {
			v = -1
		}
	}()
	q, r := leaf.DivMod(n, d)
	return q*d + r
}

func main() {
	const count = 1 << 20
	total := 0
	for i := range count {
		total += step(i, i&63)
	}
	// Every 64th input contributes -1 instead of its index.
	const failed = count / 64
	if total == count*(count-1)/2-64*failed*(failed-1)/2-failed {
		println("ok")
	}
}
