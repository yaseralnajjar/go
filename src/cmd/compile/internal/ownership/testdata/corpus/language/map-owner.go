// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	m := make(map[int]*int)
	p := new(int)
	*p = 2
	m[0] = p
	if *m[0] == 2 {
		println("ok")
	}
}
