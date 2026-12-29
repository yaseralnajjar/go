// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

// Cut splits s around the first occurrence of sep. Both substrings
// borrow s, including the empty suffix when there is no match.
func Cut(s, sep string) (string, string, bool) {
	i := Index(s, sep)
	if i >= 0 && i <= len(s) {
		end := i + len(sep)
		if end >= 0 && end <= len(s) {
			return s[:i], s[end:], true
		}
	}
	return s, s[:0], false
}

// CutLast splits s around the last occurrence of sep. Both substrings
// borrow s, including the empty suffix when there is no match.
func CutLast(s, sep string) (string, string, bool) {
	i := LastIndex(s, sep)
	if i >= 0 && i <= len(s) {
		end := i + len(sep)
		if end >= 0 && end <= len(s) {
			return s[:i], s[end:], true
		}
	}
	return s, s[:0], false
}

// CutPrefix removes prefix from s and reports whether it matched.
func CutPrefix(s, prefix string) (string, bool) {
	if len(prefix) <= len(s) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

// CutSuffix removes suffix from s and reports whether it matched.
func CutSuffix(s, suffix string) (string, bool) {
	if len(suffix) <= len(s) && s[len(s)-len(suffix):] == suffix {
		return s[:len(s)-len(suffix)], true
	}
	return s, false
}
