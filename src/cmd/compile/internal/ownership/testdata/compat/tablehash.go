// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "github.com/cespare/xxhash/v2"

var alphabet = [...]byte{'a', 'b', 'c', 'd'}

func hash(out chan uint64) {
	out <- xxhash.Sum64(alphabet[:3:3])
}

func main() {
	out := make(chan uint64)
	go hash(out)
	a := xxhash.Sum64(alphabet[:1])
	empty := xxhash.Sum64(alphabet[4:])
	if <-out == 0x44bc2cf5ad770999 && a == 0xd24ec4f1a98c6e5b && empty == 0xef46db3751d8e999 {
		println("ok")
	}
}
