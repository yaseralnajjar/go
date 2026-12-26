// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import (
	"unicode"
	"unicode/utf8"
)

// ToLower returns s with all Unicode letters mapped to their lower case.
func ToLower(s string) string { return changeCase(s, unicode.LowerCase) }

// ToUpper returns s with all Unicode letters mapped to their upper case.
func ToUpper(s string) string { return changeCase(s, unicode.UpperCase) }

// ToTitle returns s with all Unicode letters mapped to their title case.
func ToTitle(s string) string { return changeCase(s, unicode.TitleCase) }

func changeCase(s string, which int) string {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r < utf8.RuneSelf {
			if which == unicode.LowerCase {
				if 'A' <= r && r <= 'Z' {
					r += 'a' - 'A'
				}
			} else if 'a' <= r && r <= 'z' {
				r -= 'a' - 'A'
			}
			b = append(b, byte(r))
			continue
		}
		// Range decodes each malformed byte as RuneError. Re-encode
		// even unchanged runes, just as Map does on malformed input.
		b = utf8.AppendRune(b, unicode.To(which, r))
	}
	return string(b)
}
