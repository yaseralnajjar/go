// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strings"

	"github.com/cespare/xxhash/v2"
)

// Keep two UTF-8 snapshots and the converted bytes alive during
// dispatch. Every request crosses a select in each direction.
func worker(left, right <-chan int, out chan<- uint64) {
	for range 4096 {
		src := strings.ToValidUTF8(" \xffABC\t", " ")
		text := strings.TrimFunc(src, func(r rune) bool { return r <= ' ' })
		key := strings.Map(func(r rune) rune { return r + 'a' - 'A' }, text)
		b := []byte(key)
		n := 0
		select {
		case x := <-left:
			n = x
		case x := <-right:
			n = -x
		}
		select {
		case out <- xxhash.Sum64(b) ^ uint64(n):
		case <-left:
			return
		}
	}
	close(out)
}

func main() {
	left := make(chan int)
	right := make(chan int)
	out := make(chan uint64)
	go worker(left, right, out)
	for i := range 4096 {
		if i%2 == 0 {
			left <- i
		} else {
			right <- -i
		}
		h, ok := <-out
		if !ok || h != 0x44bc2cf5ad770999^uint64(i) {
			return
		}
	}
	if _, ok := <-out; !ok {
		println("ok")
	}
}
