// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func head(s []int) []int { return s[:1] }
func main() {
	s := make([]int, 2)
	s[0] = 1
	v := head(s)
	if v[0] == 1 {
		println("ok")
	}
}
