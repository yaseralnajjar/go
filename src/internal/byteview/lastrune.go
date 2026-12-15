// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

package byteview

import "unicode/utf8"

// LastRune returns the final rune and its size. An invalid suffix
// consumes exactly one byte. Limit the search to one UTF-8 sequence,
// even for a long run of invalid continuation bytes.
func LastRune(s string) (rune, int) {
	if len(s) == 0 {
		return utf8.RuneError, 0
	}
	for k := len(s) - 1; k >= 0 && len(s)-k <= utf8.UTFMax; k-- {
		i := k
		if i < 0 || i >= len(s) {
			break
		}
		if s[i]&0xc0 == 0x80 {
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if n == len(s)-i {
			return r, n
		}
		break
	}
	return utf8.RuneError, 1
}
