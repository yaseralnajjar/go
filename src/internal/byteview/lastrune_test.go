// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package byteview

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLastRune(t *testing.T) {
	check := func(s string) {
		r, n := LastRune(s)
		want, size := utf8.DecodeLastRuneInString(s)
		if r != want || n != size {
			t.Fatalf("%x: (%U,%d), want (%U,%d)", s, r, n, want, size)
		}
	}
	for i := range 256 {
		for j := range 256 {
			check(string([]byte{byte(i), byte(j)}))
		}
	}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if utf8.ValidRune(r) {
			check(string(r))
		}
	}
	check(strings.Repeat("\x80", 1<<20))
}

func FuzzLastRune(f *testing.F) {
	for _, s := range []string{"", "π", "a\xff", "\x80\x80\x80\x80", "\xc0\x80", "\xed\xa0\x80", "\xf4\x90\x80\x80", "🌍�"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		// Only the last four bytes can influence the result. Include
		// several complete and partial runes on each reverse traversal.
		if len(s) > 64 {
			s = s[len(s)-64:]
		}
		for {
			r, n := LastRune(s)
			want, size := utf8.DecodeLastRuneInString(s)
			if r != want || n != size {
				t.Fatalf("%x: (%U,%d), want (%U,%d)", s, r, n, want, size)
			}
			if len(s) == 0 {
				break
			}
			s = s[:len(s)-n]
		}
	})
}
