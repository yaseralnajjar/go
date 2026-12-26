// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const entries = 4096

// The handle is saved before the first allocation. The handler must
// read the last table, including updates made after each growth.
func main() {
	m := make(map[int]int)
	defer func(values map[int]int) {
		if recover() != nil && len(values) == entries {
			for i := range entries {
				v, ok := values[i]
				if !ok || v != i^7 {
					return
				}
			}
			clear(values)
			if len(values) == 0 {
				println("ok")
			}
		}
	}(m)
	for i := range entries {
		m[i] = i ^ 7
	}
	panic(1)
}
