// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "github.com/cespare/xxhash/v2"

// A rejected record never reaches the digest or recovery handler.
// A corrupt record visits the handler before the next comparison.
func verify(data []byte, expected uint64) bool {
	if len(data) == 0 {
		panic("empty record")
	}
	return xxhash.Sum64(data) == expected
}

func check(active bool, data []byte, expected uint64, failures *int) (ok bool) {
	defer func(p *int) {
		if recover() != nil {
			*p++
		}
	}(failures)
	return active && verify(data, expected)
}

func main() {
	const digest = 0xd24ec4f1a98c6e5b
	full := []byte{'a'}
	empty := full[:0]
	errors := new(int)
	for range 4096 {
		if check(false, empty, digest, errors) || check(true, empty, digest, errors) ||
			!check(true, full, digest, errors) || check(true, full, digest+1, errors) {
			return
		}
	}
	if *errors == 4096 {
		println("ok")
	}
}
