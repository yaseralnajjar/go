// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

//go:noinline
func check(src []byte) bool {
	dst := slices.Clone(src)
	if len(dst) == 0 || !slices.Equal(src, dst) {
		return false
	}
	dst[0]++
	return !slices.Equal(src, dst)
}

func main() {
	buf := make([]byte, 4096)
	for i := range buf {
		buf[i] = byte(i)
	}
	for range 4096 {
		if !check(buf) {
			return
		}
	}
	if buf[0] == 0 {
		println("ok")
	}
}
