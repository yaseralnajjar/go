// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	a := make([]int, 1, 2)
	saved := a[:2]
	a = append(a, 42)
	if saved[1] == 42 {
		println("ok")
	}
}
