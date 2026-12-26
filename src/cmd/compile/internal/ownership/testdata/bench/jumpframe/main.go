// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/jumpframe/leaf"

func main() {
	const groups = 8192
Next:
	for i := range groups * 8 {
		p := leaf.Token(i)
	Decode:
		switch *p & 7 {
		case 0:
			extra := leaf.Token(i + 1)
			leaf.Current.Sum += *extra
			fallthrough
		case 1:
			leaf.Current.Sum += *p
			continue Next
		case 2:
			leaf.Current.Skipped++
			continue Next
		case 3:
			for range 1 {
				flag := leaf.Token(1)
				leaf.Current.Skipped += *flag
				break Decode
			}
		default:
			leaf.Current.Sum += *p + 1
		}
	}
	// Group k contributes seven multiples of 8*k plus 1+1+5+6+7+8.
	got := leaf.Current
	if got.Sum == 28*groups*groups && got.Skipped == 2*groups {
		println(leaf.Status)
	}
}
