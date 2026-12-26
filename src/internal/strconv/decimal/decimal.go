// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

// Package decimal formats integers for the checked syscall and strconv packages.
package decimal

// Format formats u in base ten, interpreting u as a negative int64
// when neg is true. Keep division by ten constant so SSA can use multiplication.
func Format(u uint64, neg bool) string {
	// Taking the magnitude in unsigned arithmetic handles MinInt64.
	if neg {
		u = -u
	}
	// Fill the buffer from the end. The sign, if needed, occupies
	// one extra iteration after the last digit.
	buf := make([]byte, 20)
	for i := range buf {
		j := len(buf) - 1 - i
		if i > 0 && u == 0 {
			buf[j] = '-'
			return string(buf[j:])
		}
		buf[j] = '0' + byte(u%10)
		u /= 10
		if u == 0 && !neg {
			return string(buf[j:])
		}
	}
	return string(buf)
}
