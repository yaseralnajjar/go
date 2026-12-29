// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/blockid/leaf"

func main() {
	const count = 1 << 18
	var total, short, invalid int
	for i := range count {
		s := "aBcDeFgHiJkLmNoP"
		switch i & 15 {
		case 0:
			s = "short"
		case 1:
			s = "aBcDeFgHiJkLmNo?"
		}
		id, err := leaf.Parse(s)
		if err != nil {
			if id != (leaf.ID{}) {
				return
			}
			if err.Error() == "length" {
				short++
			}
			if err.Error() == "character" {
				invalid++
			}
			continue
		}
		for _, b := range id {
			total += int(b)
		}
	}
	const sum = ('a' + 'p') * 16 / 2
	if short == count/16 && invalid == count/16 && total == sum*14*(count/16) {
		println("ok")
	}
}
