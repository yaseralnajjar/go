// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package byteview

import (
	"strings"
	"testing"
	"unicode"
)

// Compare the exact byte offsets. Equal contents alone can mask a
// projection of the wrong part of a mutable backing slice.
func FuzzTrimBounds(f *testing.F) {
	f.Add("", "")
	f.Add("\t\u00a0\u3000\n", " ")
	f.Add("πabπ", "π")
	f.Add("🕓a🕓", "🕓a")
	f.Add("\x80\xc0\x00\xff\xef\xbf\xbd", "\xff")
	f.Add("\xf0\x90\x80\x80\x80\x80", "\U00010000�")
	f.Fuzz(func(t *testing.T, s, cutset string) {
		for _, space := range []bool{false, true} {
			var left, right string
			if space {
				left = strings.TrimLeftFunc(s, unicode.IsSpace)
				right = strings.TrimRightFunc(s, unicode.IsSpace)
			} else {
				left = strings.TrimLeft(s, cutset)
				right = strings.TrimRight(s, cutset)
			}
			wantLo := len(s) - len(left)
			if len(left) == 0 {
				wantLo = -1
			}
			lo, hi := TrimLeftIndex(s, cutset, space), TrimRightIndex(s, cutset, space)
			if lo != wantLo || hi != len(right) {
				t.Fatalf("trim %q by %q, space=%t: got (%d,%d), want (%d,%d)", s, cutset, space, lo, hi, wantLo, len(right))
			}
		}
	})
}
