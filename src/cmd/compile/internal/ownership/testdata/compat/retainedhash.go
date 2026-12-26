// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"example.org/ownership-compatibility/buckets"
	"github.com/cespare/xxhash/v2"
)

// A diagnostic registered for the first batch needs its original
// digest, including when the loop publishes several newer batches.
func check(first *buckets.Count) {
	if first.Bytes != 1 || first.Digest != 0xd24ec4f1a98c6e5b {
		println("bad")
	}
}

func batch(data []byte) *buckets.Pair {
	p := new(buckets.Pair)
	p.Right.Bytes = len(data)
	p.Right.Digest = xxhash.Sum64(data)
	return p
}

func main() {
	a := []byte{97}
	b := []byte{97, 98, 99}
	p := batch(a)
	defer check(buckets.Right(p))
	var combined uint64
	for i := range 1001 {
		if i%2 == 0 {
			p = batch(b)
		} else {
			p = batch(a)
		}
		combined ^= p.Right.Digest
	}
	if combined == 0x44bc2cf5ad770999 && *buckets.Total(p) == 3 {
		println("ok")
	}
}
