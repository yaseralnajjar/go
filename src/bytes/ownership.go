// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package bytes provides functions for the manipulation of byte slices.
// Comparisons and searches borrow their inputs for the duration of the call.
package bytes

import "internal/byteview"

// Equal reports whether a and b have the same length and contents.
// A nil slice is equivalent to an empty slice.
func Equal(a, b []byte) bool { return byteview.Equal(string(a), string(b)) }

// Compare compares a and b lexicographically.
func Compare(a, b []byte) int { return byteview.Compare(string(a), string(b)) }

// HasPrefix reports whether s begins with prefix.
func HasPrefix(s, prefix []byte) bool { return byteview.HasPrefix(string(s), string(prefix)) }

// HasSuffix reports whether s ends with suffix.
func HasSuffix(s, suffix []byte) bool { return byteview.HasSuffix(string(s), string(suffix)) }

// IndexByte returns the first index of c in s, or -1.
func IndexByte(s []byte, c byte) int { return byteview.IndexByte(string(s), c) }

// LastIndexByte returns the last index of c in s, or -1.
func LastIndexByte(s []byte, c byte) int { return byteview.LastIndexByte(string(s), c) }

// IndexRune returns the byte index of the first occurrence of r in s,
// or -1. Range also matches malformed UTF-8 when r is the replacement rune.
func IndexRune(s []byte, r rune) int { return byteview.IndexRune(string(s), r) }

// ContainsRune reports whether s contains r.
func ContainsRune(s []byte, r rune) bool { return byteview.ContainsRune(string(s), r) }

// IndexAny returns the first byte index of any code point in chars, or -1.
func IndexAny(s []byte, chars string) int { return byteview.IndexAny(string(s), chars) }

// LastIndexAny returns the last byte index of any code point in chars, or -1.
func LastIndexAny(s []byte, chars string) int { return byteview.LastIndexAny(string(s), chars) }

// ContainsAny reports whether s contains any code point in chars.
func ContainsAny(s []byte, chars string) bool { return byteview.ContainsAny(string(s), chars) }

// Index returns the first byte index of sep in s, or -1.
func Index(s, sep []byte) int { return byteview.Index(string(s), string(sep)) }

// LastIndex returns the last byte index of sep in s, or -1.
func LastIndex(s, sep []byte) int { return byteview.LastIndex(string(s), string(sep)) }

// Contains reports whether sep is a subslice of s.
func Contains(s, sep []byte) bool { return byteview.Contains(string(s), string(sep)) }

// Count counts non-overlapping instances of sep in s. An empty
// subslice matches at the start and after each decoded code point.
func Count(s, sep []byte) int { return byteview.Count(string(s), string(sep)) }

// EqualFold reports whether s and t, interpreted as UTF-8 byte slices,
// are equal under simple Unicode case-folding.
func EqualFold(s, t []byte) bool { return byteview.EqualFold(string(s), string(t)) }

// Clone returns a copy of b[:len(b)]. The result may have additional
// unused capacity. Clone(nil) returns nil.
func Clone(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte{}, b...)
}

// Replace returns a copy of s with the first n non-overlapping instances
// of old replaced by new. A negative n replaces all matches. An empty old
// matches the start of s and each following UTF-8 sequence boundary.
func Replace(s, old, new []byte, n int) []byte {
	b := byteview.Replace(string(s), string(old), string(new), n)
	return b
}

// ReplaceAll replaces every non-overlapping instance of old.
func ReplaceAll(s, old, new []byte) []byte {
	b := Replace(s, old, new, -1)
	return b
}
