// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strings"

	"github.com/cespare/xxhash/v2"
)

func digest(in <-chan []byte, out chan<- uint64) {
	b := <-in
	out <- xxhash.Sum64(b)
}

func main() {
	s := strings.ToValidUTF8(" \xff\xfeABπC\t", " ")
	text := strings.TrimFunc(s, func(r rune) bool { return r <= ' ' })
	key := strings.Map(func(r rune) rune {
		if r == 'π' {
			return -1
		}
		return r + 'a' - 'A'
	}, text)
	if len(key) != 3 {
		return
	}
	b := make([]byte, 3)
	copy(b, key)
	in := make(chan []byte)
	out := make(chan uint64)
	go digest(in, out)
	in <- b
	if <-out == 0x44bc2cf5ad770999 {
		println("ok")
	}
}
