// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package bytes

import "internal/byteview"

// TrimPrefix returns s without its leading prefix, or s if it does not match.
func TrimPrefix(s, prefix []byte) []byte {
	if len(prefix) <= len(s) && HasPrefix(s, prefix) {
		return s[len(prefix):]
	}
	return s
}

// TrimSuffix returns s without its trailing suffix, or s if it does not match.
func TrimSuffix(s, suffix []byte) []byte {
	if len(suffix) <= len(s) && HasSuffix(s, suffix) {
		return s[:len(s)-len(suffix)]
	}
	return s
}

// TrimLeft returns s without leading code points in cutset.
// An empty result is nil, even if the input was non-nil.
func TrimLeft(s []byte, cutset string) []byte {
	lo := byteview.TrimLeftIndex(string(s), cutset, false)
	if lo >= 0 && lo <= len(s) {
		return s[lo:]
	}
	return nil
}

// TrimRight returns s without trailing code points in cutset.
// Trimming the entire slice preserves the original capacity.
func TrimRight(s []byte, cutset string) []byte {
	hi := byteview.TrimRightIndex(string(s), cutset, false)
	if hi >= 0 && hi <= len(s) {
		return s[:hi]
	}
	return s
}

// Trim returns s without leading and trailing code points in cutset.
func Trim(s []byte, cutset string) []byte {
	return trimRunes(s, cutset, false)
}

// TrimSpace returns s without leading and trailing Unicode white space.
func TrimSpace(s []byte) []byte {
	return trimRunes(s, "", true)
}

func trimRunes(s []byte, cutset string, space bool) []byte {
	lo := byteview.TrimLeftIndex(string(s), cutset, space)
	if lo >= 0 {
		hi := byteview.TrimRightIndex(string(s), cutset, space)
		if lo <= hi && hi <= len(s) {
			return s[lo:hi]
		}
	}
	return nil
}
