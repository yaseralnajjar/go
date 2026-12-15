// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package strings provides allocation-free comparisons and searches
// on the checked runtime.
package strings

import (
	"internal/byteview"
	"math/bits"
)

// Compare compares a and b lexicographically.
func Compare(a, b string) int { return byteview.Compare(a, b) }

// HasPrefix reports whether s begins with prefix.
func HasPrefix(s, prefix string) bool { return byteview.HasPrefix(s, prefix) }

// HasSuffix reports whether s ends with suffix.
func HasSuffix(s, suffix string) bool { return byteview.HasSuffix(s, suffix) }

// IndexByte returns the first index of c in s, or -1.
func IndexByte(s string, c byte) int { return byteview.IndexByte(s, c) }

// LastIndexByte returns the last index of c in s, or -1.
func LastIndexByte(s string, c byte) int { return byteview.LastIndexByte(s, c) }

// IndexRune returns the byte index of the first occurrence of r in s,
// or -1. Range also matches malformed UTF-8 when r is the replacement rune.
func IndexRune(s string, r rune) int { return byteview.IndexRune(s, r) }

// ContainsRune reports whether s contains r.
func ContainsRune(s string, r rune) bool { return byteview.ContainsRune(s, r) }

// IndexAny returns the first byte index of any code point in chars, or -1.
func IndexAny(s, chars string) int { return byteview.IndexAny(s, chars) }

// LastIndexAny returns the last byte index of any code point in chars, or -1.
func LastIndexAny(s, chars string) int { return byteview.LastIndexAny(s, chars) }

// ContainsAny reports whether s contains any code point in chars.
func ContainsAny(s, chars string) bool { return byteview.ContainsAny(s, chars) }

// Index returns the first byte index of substr in s, or -1.
func Index(s, substr string) int { return byteview.Index(s, substr) }

// LastIndex returns the last byte index of substr in s, or -1.
func LastIndex(s, substr string) int { return byteview.LastIndex(s, substr) }

// Contains reports whether substr is a substring of s.
func Contains(s, substr string) bool { return byteview.Contains(s, substr) }

// Count counts non-overlapping instances of substr in s. An empty
// substring matches at the start and after each decoded code point.
func Count(s, substr string) int { return byteview.Count(s, substr) }

// TrimPrefix returns s without its leading prefix, if present.
func TrimPrefix(s, prefix string) string {
	if len(prefix) <= len(s) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

// TrimSuffix returns s without its trailing suffix, if present.
func TrimSuffix(s, suffix string) string {
	if len(suffix) <= len(s) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)]
	}
	return s
}

// Replace returns a copy of s with the first n non-overlapping instances
// of old replaced by new. A negative n replaces all matches.
func Replace(s, old, new string, n int) string {
	if n == 0 || old == new || len(old) > len(s) {
		return s
	}
	b := make([]byte, 0, len(s))
	start := 0
	if len(old) == 0 {
		// Range identifies boundaries, including one per malformed byte.
		// Copy the original bytes so malformed inputs are never re-encoded.
		for i := range s {
			if n == 0 {
				break
			}
			lo := start
			if 0 <= lo && lo <= i {
				b = append(b, s[lo:i]...)
			}
			b = append(b, new...)
			start = i
			if n > 0 {
				n--
			}
		}
	} else if len(old) == 1 {
		// A byte delimiter can match inside a UTF-8 sequence. Scan the
		// input once without constructing a suffix for each search.
		c := old[0]
		for i := range len(s) {
			if s[i] != c {
				continue
			}
			lo := start
			if 0 <= lo && lo <= i {
				b = append(b, s[lo:i]...)
			}
			b = append(b, new...)
			start = i + 1
			if n > 0 {
				n--
				if n == 0 {
					break
				}
			}
		}
	} else {
		// Each iteration consumes at least one byte, even if new is empty.
		for range len(s) {
			if n == 0 {
				break
			}
			lo := start
			if 0 <= lo && lo <= len(s) {
				j := Index(s[lo:], old)
				if j < 0 {
					break
				}
				hi := lo + j
				if lo <= hi && hi <= len(s) {
					b = append(b, s[lo:hi]...)
				}
				b = append(b, new...)
				start = hi + len(old)
				if n > 0 {
					n--
				}
			}
		}
	}
	lo := start
	if 0 <= lo && lo <= len(s) {
		b = append(b, s[lo:]...)
	}
	if len(old) == 0 && n != 0 {
		b = append(b, new...)
	}
	return string(b)
}

// ReplaceAll returns a copy of s with all non-overlapping instances of
// old replaced by new.
func ReplaceAll(s, old, new string) string { return Replace(s, old, new, -1) }

// Join concatenates the elements of elems, placing sep between them.
func Join(elems []string, sep string) string {
	if len(elems) == 0 {
		return ""
	}
	if len(elems) == 1 {
		return elems[0]
	}
	// The list of headers fits in a checked stack frame. Even with
	// maximum-size strings, their total length fits in an int.
	// Bound the hint by the allocation limit and keep append checked.
	size := len(sep) * (len(elems) - 1)
	for _, s := range elems {
		size += len(s)
	}
	n := min(max(size, 0), 1<<48)
	b := make([]byte, 0, n)
	for i, s := range elems {
		if i != 0 {
			b = append(b, sep...)
		}
		b = append(b, s...)
	}
	return string(b)
}

// Split slices s into all substrings separated by sep.
func Split(s, sep string) []string {
	parts := genSplit(s, sep, -1, false)
	return parts
}

// SplitAfter slices s after each instance of sep.
func SplitAfter(s, sep string) []string {
	parts := genSplit(s, sep, -1, true)
	return parts
}

// SplitN slices s into at most n substrings. A negative n is unlimited.
func SplitN(s, sep string, n int) []string {
	parts := genSplit(s, sep, n, false)
	return parts
}

// SplitAfterN splits after each separator, returning at most n substrings.
func SplitAfterN(s, sep string, n int) []string {
	parts := genSplit(s, sep, n, true)
	return parts
}

// Match the capacity of the ordinary implementation even when fewer
// than n pieces exist. Only a prefix of the allocated array is returned.
func genSplit(s, sep string, n int, after bool) []string {
	if n == 0 {
		return nil
	}
	if len(sep) == 0 {
		parts := explode(s, n)
		return parts
	}
	if n < 0 {
		n = Count(s, sep) + 1
	}
	count := max(0, min(n, len(s)+1))
	a := make([]string, count)
	start := 0
	for i := range len(a) {
		lo := start
		if 0 <= lo && lo <= len(s) {
			j := -1
			if i+1 < len(a) {
				j = Index(s[lo:], sep)
			}
			if j < 0 {
				a[i] = s[lo:]
				end := i + 1
				if 0 <= end && end <= len(a) {
					return a[:end]
				}
				break
			}
			start = lo + j + len(sep)
			stop := lo + j
			if after {
				stop = start
			}
			hi := stop
			if lo <= hi && hi <= len(s) {
				a[i] = s[lo:hi]
			}
		}
	}
	return a
}

// A range index marks the beginning of a decoded rune, including a
// one-byte error. Slicing the original bytes preserves malformed UTF-8.
func explode(s string, n int) []string {
	runes := Count(s, "") - 1
	if n < 0 || n > runes {
		n = runes
	}
	count := max(n, 0)
	a := make([]string, count)
	start, used := 0, 0
	for i := range s {
		if i == 0 {
			continue
		}
		if used+1 >= len(a) {
			break
		}
		lo := start
		k := used
		if 0 <= lo && lo <= i && 0 <= k && k < len(a) {
			a[k] = s[lo:i]
		}
		used++
		start = i
	}
	lo := start
	k := used
	if 0 <= lo && lo <= len(s) && 0 <= k && k < len(a) {
		a[k] = s[lo:]
	}
	return a
}

// Clone returns a fresh copy of s. Checked concatenation copies even
// when only one operand is nonempty.
func Clone(s string) string {
	// Fill an exact-sized buffer. The returned string can take over
	// the complete allocation, including a run of pooled pages.
	b := make([]byte, 0, len(s))
	b = append(b, s...)
	return string(b)
}

// Repeat returns a new string consisting of count copies of s.
// It panics if count is negative or the output length overflows.
func Repeat(s string, count int) string {
	if count < 0 || len(s) > 0 && count > (1<<63-1)/len(s) {
		panic("strings: invalid Repeat count")
	}
	if count == 0 || len(s) == 0 {
		return ""
	}
	if count == 1 {
		return s
	}
	n := min(max(len(s)*count, 0), 1<<48)
	b := make([]byte, 0, n)
	// Read count from the most significant bit down. Each step
	// doubles the prefix and optionally appends one more copy.
	// The final append fills the allocation exactly.
	b = append(b, s...)
	shifts := bits.Len(uint(count)) - 1
	for i := range shifts {
		b = append(b, b...)
		if count>>uint(shifts-1-i)&1 != 0 {
			b = append(b, s...)
		}
	}
	return string(b)
}
