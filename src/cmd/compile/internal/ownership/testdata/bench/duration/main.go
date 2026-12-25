// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Exercise compound durations, fractions, and both invalid unit and overflow paths.
package main

import "time"

func main() {
	var total time.Duration
	var invalid int
	for i := range 32768 {
		s := "2m0.125s"
		switch i % 4 {
		case 1:
			s = "-.5µs"
		case 2:
			s = "4ticks"
		case 3:
			s = "9223372036854775808ns"
		}
		d, err := time.ParseDuration(s)
		if err != nil {
			invalid++
		}
		total += d
	}
	if invalid == 16384 && total == 8192*(120125000000-500) {
		println("ok")
	}
}
