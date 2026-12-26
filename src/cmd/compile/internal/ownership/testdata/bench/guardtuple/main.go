// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

type small uint8
type word uint64

func split[A ~uint64, B ~uint8](v A, n B) (A, B) {
	if n == 0 {
		panic(1)
	}
	return v / A(n), B(v % A(n))
}

// A failed split must leave both named results unchanged.
func parts(v word, n small) (a word, b small) {
	a, b = 3, 1
	defer func() { recover() }()
	a, b = split(v, n)
	return
}

func main() {
	for i := range 1 << 18 {
		n := small(i)
		a, b := parts(word(i), n)
		if n == 0 {
			if a != 3 || b != 1 {
				return
			}
		} else if a*word(n)+word(b) != word(i) || b >= n {
			return
		}
	}
	println("ok")
}
