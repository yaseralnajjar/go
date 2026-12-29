// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"example.org/ownership-compatibility/buckets"
	"github.com/cespare/xxhash/v2"
)

func record(p *buckets.Pair, s []byte) {
	h := xxhash.Sum64(s)
	if h>>63 == 0 {
		r := buckets.Right(p)
		r.Bytes += len(s)
		r.Digest ^= h
	} else {
		l := buckets.Left(p)
		l.Bytes += len(s)
		l.Digest ^= h
	}
}

func main() {
	p := new(buckets.Pair)
	a := []byte{97}
	b := []byte{97, 98, 99}
	for range 1001 {
		record(p, a)
		record(p, b)
	}
	if p.Left.Bytes == 1001 && *buckets.Total(p) == 3003 && p.Left.Digest == 0xd24ec4f1a98c6e5b && p.Right.Digest == 0x44bc2cf5ad770999 {
		println("ok")
	}
}
