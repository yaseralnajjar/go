// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	const width = 256
	s := make([]*int, 0, width)
	for batch := range 256 {
		for i := range width {
			p := new(int)
			*p = batch*width + i
			s = append(s, p)
		}
		for len(s) > 0 {
			p := s[len(s)-1]
			s = s[:len(s)-1]
			if *p != batch*width+len(s) {
				return
			}
		}
	}
	println("ok")
}
