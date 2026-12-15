// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build ignore

package main

func main() {
	m := make(map[int]int)
	for i := range batches {
		for j := range operations / width {
			base := i*operations + j*width
			for k := range width {
				m[k] = base + k
			}
			if len(m) != width {
				return
			}
			for k := range width {
				n, ok := m[k]
				if !ok || n != base+k {
					return
				}
				if (j+k)&1 == 0 {
					delete(m, k)
				}
			}
		}
		if len(m) != width/2 {
			return
		}
		checkpoint()
	}
}
