// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

func window[S ~[]E, E any](s S, lo, hi int) S {
	if 0 <= lo && lo <= hi && hi <= len(s) {
		return s[lo:hi]
	}
	return nil
}

func main() {
	s := make([]uint64, 128, 256)
	for i := range 1 << 20 {
		start := i & 63
		w := window(s, start, start+32)
		v := slices.Clip(w)
		if len(v) != 32 || cap(v) != 32 {
			return
		}
		v[0]++
	}
	for i, x := range s {
		if i < 64 && x != 1<<14 || i >= 64 && x != 0 {
			return
		}
	}
	println("ok")
}
