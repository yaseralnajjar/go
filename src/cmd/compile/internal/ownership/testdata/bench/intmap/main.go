// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	counts := make(map[uint16]uint32)
	for i := range 131072 {
		k := uint16((i * 37) & 255)
		counts[k]++
	}
	var sum uint32
	for i := range 256 {
		v, ok := counts[uint16(i)]
		if !ok || v != 512 {
			return
		}
		sum += v
		delete(counts, uint16(i))
	}
	if sum == 131072 && len(counts) == 0 {
		println("ok")
	}
}
