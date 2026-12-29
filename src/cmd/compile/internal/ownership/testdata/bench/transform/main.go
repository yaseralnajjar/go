// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "slices"

//go:noinline
func transform(src []uint32) uint32 {
	dst := make([]uint32, len(src))
	for i, v := range src {
		p := &dst[i]
		*p = v + 1
	}
	slices.Reverse(dst)
	var sum uint32
	for i, v := range dst {
		sum += uint32(i) * v
	}
	return sum
}

func main() {
	var buf [1024]uint32
	for i := range buf {
		buf[i] = uint32(i)
	}
	for range 8192 {
		if transform(buf[:]) != 1024*1023*1025/6 {
			return
		}
	}
	println("ok")
}
