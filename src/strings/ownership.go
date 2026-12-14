// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package strings provides allocation-free comparisons and searches
// on the checked runtime.
package strings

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

// IndexByte returns the first index of c in s, or -1.
func IndexByte(s string, c byte) int {
	for i := range len(s) {
		if s[i] == c {
			return i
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
	return search(s, substr, firstMatch)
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
	return search(s, substr, countMatches)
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
	b := make([]byte, 0, 64)
	for i, s := range elems {
		if i != 0 {
			b = append(b, sep...)
		}
		b = append(b, s...)
	}
	return string(b)
}
