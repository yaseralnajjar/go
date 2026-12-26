// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strings"

	"github.com/cespare/xxhash/v2"
)

// Exercise every tail of the hash loop, including exact boundaries,
// with both a mutable copy and an immediate read-only loan.
func hash(text string) uint64 {
	b := []byte(text)
	return xxhash.Sum64(b)
}

func main() {
	const input = "abcdef0123456789"
	full := strings.Repeat(input, 17)
	for i := range len(full) {
		if i >= 0 && i < len(full) {
			s := full[:i]
			want := make([]byte, len(s))
			copy(want, s)
			h := xxhash.Sum64(want)
			if hash(s) != h || xxhash.Sum64([]byte(s)) != h {
				return
			}
		}
	}
	println("ok")
}
