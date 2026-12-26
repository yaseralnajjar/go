// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package bytealg

import (
	"bytes"
	"strings"
	"testing"
)

// Use the stock library as an independent oracle. Include non-UTF-8
// separators, which must never be converted to Unicode code points.
func FuzzByteAlgorithms(f *testing.F) {
	f.Add("", "", byte(0))
	f.Add("aaaaa", "aa", byte('a'))
	f.Add("a\x00b\xffc\xff", "\xff", byte(0xff))
	f.Add(strings.Repeat("abc", 999), strings.Repeat("bca", 17), byte('b'))
	f.Fuzz(func(t *testing.T, s, sep string, c byte) {
		if len(s) > 65536 || len(sep) > 512 {
			return
		}
		a, b := []byte(s), []byte(sep)
		if Equal(a, b) != bytes.Equal(a, b) || Compare(a, b) != bytes.Compare(a, b) || CompareString(s, sep) != strings.Compare(s, sep) {
			t.Fatal("comparison mismatch")
		}
		if n := bytes.Count(a, []byte{c}); Count(a, c) != n || CountString(s, c) != n {
			t.Fatal("byte count mismatch")
		}
		if i := bytes.IndexByte(a, c); IndexByte(a, c) != i || IndexByteString(s, c) != i {
			t.Fatal("first byte mismatch")
		}
		if i := bytes.LastIndexByte(a, c); LastIndexByte(a, c) != i || LastIndexByteString(s, c) != i {
			t.Fatal("last byte mismatch")
		}
		if i := bytes.Index(a, b); Index(a, b) != i || IndexString(s, sep) != i || IndexRabinKarp(s, sep) != i || IndexRabinKarp(a, b) != i {
			t.Fatal("first substring mismatch")
		}
		if i := bytes.LastIndex(a, b); LastIndexRabinKarp(s, sep) != i || LastIndexRabinKarp(a, b) != i {
			t.Fatal("last substring mismatch")
		}
	})
}
