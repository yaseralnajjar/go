// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io/fs"

func main() {
	total := 0
	for i := range 1 << 17 {
		path := "example.org/lib/π/pkg/data.json"
		switch i & 3 {
		case 1:
			path = "example.org/lib/.../👑/data.json"
		case 2:
			path = "example.org/lib/../pkg/data.json"
		case 3:
			path = "example.org/lib/π/pkg/data.\xff"
		}
		if fs.ValidPath(path) {
			total++
		}
	}
	if total == 1<<16 {
		println("ok")
	}
}
