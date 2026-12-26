// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func transform(r rune) rune {
	switch r {
	case 'π':
		return '中'
	case 'x':
		return -1
	}
	return r
}

func main() {
	for range 1 << 16 {
		s := strings.ToValidUTF8("!!πa\xff\x80!", "x")
		calls := 0
		view := strings.TrimFunc(s, func(r rune) bool {
			calls++
			return r == '!'
		})
		mapped := strings.Map(transform, view)
		if mapped != "中a" || view != "πax" || calls != 5 {
			return
		}
	}
	println("ok")
}
