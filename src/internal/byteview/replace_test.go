// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package byteview

import (
	"bytes"
	"testing"
)

func FuzzReplace(f *testing.F) {
	f.Add("", "", "", 0)
	f.Add("", "", "", 1)
	f.Add("abaaba", "aba", "", -1)
	f.Add("λ\xff🙂", "", "x", 3)
	f.Add("éé", "\xa9", "a", 1)
	f.Fuzz(func(t *testing.T, s, old, repl string, n int) {
		// Bound the maximum expansion independently of match count.
		if len(s) > 65536 || len(repl) > 1<<20/(len(s)+1) {
			t.Skip()
		}
		got := Replace(s, old, repl, n)
		want := bytes.Replace([]byte(s), []byte(old), []byte(repl), n)
		if (got == nil) != (want == nil) || !bytes.Equal(got, want) {
			t.Fatalf("got %q (nil=%t), want %q (nil=%t)", got, got == nil, want, want == nil)
		}
	})
}
