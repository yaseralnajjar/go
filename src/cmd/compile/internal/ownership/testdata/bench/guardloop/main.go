// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// Each group of eight scans has four failures and four successes.
// The limit check skips the failing call when stop equals the limit.
func available(i, stop int) bool {
	if i == stop {
		panic("short input")
	}
	return true
}

func scan(limit, stop int) (n int) {
	defer func() {
		if recover() != nil {
			n = -n - 1
		}
	}()
	for n < limit && available(n, stop) {
		n++
	}
	return
}

func main() {
	const scans = 1 << 18
	sum := 0
	for i := range scans {
		sum += scan(4, i&7)
	}
	// Each group contributes -1 -2 -3 -4 +4 +4 +4 +4.
	if sum == 6*(scans/8) {
		println("ok")
	}
}
