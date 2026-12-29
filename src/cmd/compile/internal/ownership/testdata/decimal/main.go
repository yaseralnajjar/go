// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "internal/strconv"

// Keep exactly one result alive across the print.
func emit(i int) {
	s := strconv.Itoa(i)
	println(s)
}

func main() {
	emit(0)
	emit(1<<63 - 1)
	emit(-1 << 63)
	for i := range 4097 {
		emit(i - 2048)
	}
	// Sample both sides of every power of ten that fits in int64.
	n := 1
	for range 19 {
		for j := range 5 {
			emit(n + j - 2)
			emit(-n + j - 2)
		}
		n *= 10
	}
	// Fill out the rest of the domain with a repeatable sequence.
	u := uint64(0xacf72065bb5c1049)
	for range 32768 {
		u = u*6364136223846793005 + 1442695040888963407
		emit(int(u))
	}
}
