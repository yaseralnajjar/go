// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	s := make([]int, 1, 1)
	s[0] = 5
	t := s[:]
	s = append(s, 3)
	s[0] = 1
	if t[0] == 5 {
		println("ok")
	}
}
