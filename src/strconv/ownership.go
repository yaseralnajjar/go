// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strconv

import "errors"

// ErrRange indicates that a value is out of range for the target type.
var ErrRange = errors.New("value out of range")

// ErrSyntax indicates invalid syntax for the target type.
var ErrSyntax = errors.New("invalid syntax")

// IntSize is the size in bits of an int or uint value.
const IntSize = 32 << (^uint(0) >> 63)

// FormatBool returns "true" or "false" according to the value of b.
func FormatBool(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// Itoa returns the decimal representation of i.
func Itoa(i int) string {
	return FormatInt(int64(i), 10)
}

// Keep division by ten constant so SSA can use multiplication.
func decimal(u uint64, neg bool) string {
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

// FormatInt returns the string representation of i in the given base,
// for 2 <= base <= 36. The result uses lower-case letters for digits >= 10.
func FormatInt(i int64, base int) string {
	return formatBits(uint64(i), i < 0, base)
}

// FormatUint returns the string representation of i in the given base,
// for 2 <= base <= 36. The result uses lower-case letters for digits >= 10.
func FormatUint(i uint64, base int) string {
	return formatBits(i, false, base)
}

func formatBits(u uint64, neg bool, base int) string {
	if base < 2 || base > 36 {
		panic("strconv: illegal AppendInt/FormatInt base")
	}
	// Taking the magnitude in unsigned arithmetic handles MinInt64.
	if neg {
		u = -u
	}
	if base == 10 {
		return decimal(u, neg)
	}
	// At most 64 binary digits and one sign.
	buf := make([]byte, 65)
	for i := range buf {
		j := len(buf) - 1 - i
		if i > 0 && u == 0 {
			buf[j] = '-'
			return string(buf[j:])
		}
		digit := byte(u % uint64(base))
		if digit < 10 {
			buf[j] = '0' + digit
		} else {
			buf[j] = 'a' + digit - 10
		}
		u = u / uint64(base)
		if u == 0 && !neg {
			return string(buf[j:])
		}
	}
	return string(buf)
}
