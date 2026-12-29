// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import (
	"internal/byteview"
	"unicode/utf8"
)

// Map returns s with each rune replaced by mapping(r), omitting negative
// results. Call mapping exactly once per input rune, including malformed
// bytes. AppendRune encodes out-of-range values as RuneError.
func Map(mapping func(rune) rune, s string) string {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		mapped := mapping(r)
		if mapped >= 0 {
			b = utf8.AppendRune(b, mapped)
		}
	}
	return string(b)
}

// ToValidUTF8 replaces each run of malformed bytes in s with replacement.
func ToValidUTF8(s, replacement string) string {
	start := 0
	b := make([]byte, 0, len(s))
	for i, r := range s {
		if r != utf8.RuneError || i < 0 || i >= len(s) {
			continue
		}
		_, width := utf8.DecodeRuneInString(s[i:])
		if width != 1 {
			continue
		}
		// Adjacent invalid bytes share a single replacement, even
		// when replacement itself contains malformed bytes.
		lo := start
		if lo >= 0 && lo < i {
			b = append(b, s[lo:i]...)
		}
		if i == 0 || lo < i {
			b = append(b, replacement...)
		}
		start = i + 1
	}
	lo := start
	if lo >= 0 && lo < len(s) {
		b = append(b, s[lo:]...)
	}
	return string(b)
}

// TrimLeftFunc removes leading runes satisfying f.
func TrimLeftFunc(s string, f func(rune) bool) string {
	lo := trimLeftFuncIndex(s, f)
	if lo >= 0 && lo <= len(s) {
		return s[lo:]
	}
	return s[:0]
}

// TrimRightFunc removes trailing runes satisfying f.
func TrimRightFunc(s string, f func(rune) bool) string {
	hi := trimRightFuncIndex(s, f, 0)
	if hi >= 0 && hi <= len(s) {
		return s[:hi]
	}
	return s[:0]
}

// TrimFunc removes leading and trailing runes satisfying f.
func TrimFunc(s string, f func(rune) bool) string {
	lo := trimLeftFuncIndex(s, f)
	hi := trimRightFuncIndex(s, f, lo)
	if lo >= 0 && lo <= hi && hi <= len(s) {
		return s[lo:hi]
	}
	return s[:0]
}

func trimLeftFuncIndex(s string, f func(rune) bool) int {
	for i, r := range s {
		if !f(r) {
			return i
		}
	}
	return len(s)
}

// A stateful predicate must see exactly the suffix left by the forward
// scan. In particular, it may inspect the first unmatched rune twice.
func trimRightFuncIndex(s string, f func(rune) bool, lo int) int {
	// Each step consumes at least one byte, even for malformed UTF-8.
	end := len(s)
	for range len(s) {
		i := end
		if i <= lo || i <= 0 || i > len(s) {
			break
		}
		r, width := byteview.LastRune(s[:i])
		if !f(r) {
			return i
		}
		end = i - width
	}
	return lo
}
