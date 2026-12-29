// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	const passes, size = 256, 256
	keys := make(map[string]int)
	buf := make([]byte, 24)
	for pass := range passes {
		buf[1] = byte(pass)
		for i := range size {
			buf[0] = byte(i)
			key := string(buf)
			keys[key] = i
			keys[key]++
		}
		if len(keys) != size {
			return
		}
		for i := range size {
			buf[0] = byte(i)
			key := string(buf)
			if keys[key] != i+1 {
				return
			}
			delete(keys, key)
		}
		if len(keys) != 0 {
			return
		}
	}
	println("ok")
}
