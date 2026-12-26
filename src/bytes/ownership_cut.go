// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package bytes

// Cut splits s around the first occurrence of sep. On a miss
// the first result is s and the second is nil.
func Cut(s, sep []byte) ([]byte, []byte, bool) {
	i := Index(s, sep)
	if i >= 0 && i <= len(s) {
		end := i + len(sep)
		if end >= 0 && end <= len(s) {
			return s[:i], s[end:], true
		}
	}
	return s, nil, false
}

// CutLast splits s around the last occurrence of sep. On a miss
// the first result is s and the second is nil.
func CutLast(s, sep []byte) ([]byte, []byte, bool) {
	i := LastIndex(s, sep)
	if i >= 0 && i <= len(s) {
		end := i + len(sep)
		if end >= 0 && end <= len(s) {
			return s[:i], s[end:], true
		}
	}
	return s, nil, false
}

// CutPrefix removes prefix from s and reports whether it matched.
func CutPrefix(s, prefix []byte) ([]byte, bool) {
	if len(prefix) <= len(s) && HasPrefix(s, prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// CutSuffix removes suffix from s and reports whether it matched.
func CutSuffix(s, suffix []byte) ([]byte, bool) {
	if len(suffix) <= len(s) && HasSuffix(s, suffix) {
		return s[:len(s)-len(suffix)], true
	}
	return s, false
}
