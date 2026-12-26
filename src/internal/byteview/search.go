// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

// Package byteview implements read-only searches shared by bytes
// and strings on the checked runtime. Its string arguments can borrow
// arbitrary bytes, including malformed UTF-8, until the call returns.
package byteview

// Compare compares a and b lexicographically.
func Compare(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// HasPrefix reports whether s begins with prefix.
func HasPrefix(s, prefix string) bool {
	return len(prefix) <= len(s) && s[:len(prefix)] == prefix
}

// HasSuffix reports whether s ends with suffix.
func HasSuffix(s, suffix string) bool {
	return len(suffix) <= len(s) && s[len(s)-len(suffix):] == suffix
}

const ones = 0x0101010101010101

// IndexByte returns the first index of c in s, or -1.
func IndexByte(s string, c byte) int {
	size := len(s)
	// XOR with eight copies of c. Subtracting one in each byte
	// sets a high bit in the first zero byte. Check the matching
	// block byte by byte, since a borrow can affect the next byte.
	mask := uint64(c) * ones
	for ; len(s) >= 8; s = s[8:] {
		word := uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
		x := word ^ mask
		if (x-ones)&^x&(ones<<7) != 0 {
			break
		}
	}
	for ; len(s) > 0; s = s[1:] {
		if s[0] == c {
			return size - len(s)
		}
	}
	return -1
}

// LastIndexByte returns the last index of c in s, or -1.
func LastIndexByte(s string, c byte) int {
	for i := range len(s) {
		if s[len(s)-1-i] == c {
			return len(s) - 1 - i
		}
	}
	return -1
}

// IndexRune returns the byte index of the first occurrence of r in s,
// or -1. Range also matches malformed UTF-8 when r is the replacement rune.
func IndexRune(s string, r rune) int {
	for i, v := range s {
		if v == r {
			return i
		}
	}
	return -1
}

// ContainsRune reports whether s contains r.
func ContainsRune(s string, r rune) bool { return IndexRune(s, r) >= 0 }

// IndexAny returns the first byte index of any code point in chars, or -1.
func IndexAny(s, chars string) int {
	for i, r := range s {
		if ContainsRune(chars, r) {
			return i
		}
	}
	return -1
}

// LastIndexAny returns the last byte index of any code point in chars, or -1.
func LastIndexAny(s, chars string) int {
	match := -1
	for i, r := range s {
		if ContainsRune(chars, r) {
			match = i
		}
	}
	return match
}

// ContainsAny reports whether s contains any code point in chars.
func ContainsAny(s, chars string) bool { return IndexAny(s, chars) >= 0 }

const (
	firstMatch = iota
	lastMatch
	countMatches
)

// Index returns the first byte index of substr in s, or -1.
func Index(s, substr string) int {
	if len(substr) == 0 {
		return 0
	}
	if len(substr) == 1 {
		return IndexByte(s, substr[0])
	}
	if len(substr) > len(s) {
		return -1
	}
	// Most positions cannot end a match. Use a single byte as a
	// filter before comparing a short string. Switch to hashing if
	// the last byte is too common to rule out enough candidates.
	if len(substr) <= 32 {
		last := substr[len(substr)-1]
		// The earliest occurrence of the last byte gives a lower
		// bound on the start of any match. Keep enough leading bytes
		// for a match straddling a word boundary.
		if len(s) >= 32 {
			end := IndexByte(s, last)
			if end < 0 {
				return -1
			}
			start := end + 1 - len(substr)
			if start > 0 && start <= len(s) {
				if i := shortIndex(s[start:], substr, last); i >= 0 {
					return start + i
				}
				return -1
			}
		}
		return shortIndex(s, substr, last)
	}
	return search(s, substr, firstMatch)
}

func shortIndex(s, substr string, last byte) int {
	misses := 0
	for i := range len(s) {
		if s[i] == last && i+1 >= len(substr) {
			if s[i+1-len(substr):i+1] == substr {
				return i + 1 - len(substr)
			}
			misses++
			if misses > 8+i/16 {
				return search(s, substr, firstMatch)
			}
		}
	}
	return -1
}

// LastIndex returns the last byte index of substr in s, or -1.
func LastIndex(s, substr string) int {
	if len(substr) == 0 {
		return len(s)
	}
	if len(substr) == 1 {
		return LastIndexByte(s, substr[0])
	}
	if len(substr) > len(s) {
		return -1
	}
	first := substr[0]
	misses := 0
	for i := range len(s) {
		if i+1 >= len(substr) && s[len(s)-1-i] == first {
			if HasPrefix(s[len(s)-1-i:], substr) {
				return len(s) - 1 - i
			}
			misses++
			if misses > 8+i/16 {
				return search(s, substr, lastMatch)
			}
		}
	}
	return -1
}

// Contains reports whether substr is a substring of s.
func Contains(s, substr string) bool { return Index(s, substr) >= 0 }

// Count counts non-overlapping instances of substr in s. An empty
// substring matches at the start and after each decoded code point.
func Count(s, substr string) int {
	if len(substr) == 0 {
		n := 1
		for range s {
			n++
		}
		return n
	}
	if len(substr) == 1 {
		return CountByte(s, substr[0])
	}
	return search(s, substr, countMatches)
}

// CountByte counts occurrences of c in s.
func CountByte(s string, c byte) int {
	const low = 0x7f * ones
	mask := uint64(c) * ones
	n := 0
	for ; len(s) >= 8; s = s[8:] {
		word := uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
			uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
		x := word ^ mask
		// Unlike IndexByte, every match must be exact. Adding 127
		// to the low seven bits sets the high bit for any nonzero
		// low part, without carrying into the next byte. Include
		// the original high bit, then sum the eight zero flags.
		zero := ^((x & low) + low | x) & (ones << 7)
		n += int((zero >> 7) * ones >> 56)
	}
	for ; len(s) > 0; s = s[1:] {
		if s[0] == c {
			n++
		}
	}
	return n
}

// Use the rolling hash from internal/bytealg.IndexRabinKarp without
// depending on its assembly or the runtime CPU tables. A hash hit is
// only a candidate. Always compare the bytes before accepting a match.
func search(s, sub string, mode int) int {
	result := -1
	if mode == countMatches {
		result = 0
	}
	if len(sub) > len(s) {
		return result
	}
	const prime = 16777619
	var want, h uint32
	pow := uint32(1)
	for i := range len(sub) {
		want = want*prime + uint32(sub[i])
		pow *= prime
	}
	next := 0
	for i := range len(s) {
		h = h*prime + uint32(s[i])
		if i >= len(sub) {
			h -= pow * uint32(s[i-len(sub)])
		}
		if h == want && i+1 >= len(sub) && i+1-len(sub) >= next && s[i+1-len(sub):i+1] == sub {
			start := i + 1 - len(sub)
			if mode == firstMatch {
				return start
			}
			if mode == lastMatch {
				result = start
			} else {
				result++
				next = i + 1
			}
		}
	}
	return result
}

// Equal reports whether both inputs contain the same bytes.
func Equal(a, b string) bool { return a == b }
