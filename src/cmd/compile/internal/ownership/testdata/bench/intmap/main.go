// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const keys = 256
const updates = (131072 + keys - 1) / keys * keys

func main() {
	counts := make(map[uint16]uint32)
	for i := range updates {
		k := uint16(uint(i*37) % keys)
		counts[k]++
	}
	var sum uint32
	for i := range keys {
		v, ok := counts[uint16(i)]
		if !ok || v != updates/keys {
			return
		}
		sum += v
		delete(counts, uint16(i))
	}
	if sum == updates && len(counts) == 0 {
		println("ok")
	}
}
