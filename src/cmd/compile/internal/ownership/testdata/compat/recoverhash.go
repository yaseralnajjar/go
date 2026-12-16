// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "github.com/cespare/xxhash/v2"

// A truncated record is counted by digest. Successful records never
// reach the error counter. All three inputs are borrowed from the caller.
func decode(record []byte, failures map[uint64]int, last *int) (ok bool) {
	defer func(data []byte, counts map[uint64]int, size *int) {
		if recover() != nil {
			sum := xxhash.Sum64(data)
			counts[sum]++
			*size = len(data)
		}
	}(record, failures, last)
	if len(record) < 2 {
		panic("truncated")
	}
	return true
}

func main() {
	short := []byte{'a'}
	full := []byte{'a', 'b', 'c'}
	failures := make(map[uint64]int)
	last := new(int)
	for range 4096 {
		if decode(short, failures, last) || !decode(full, failures, last) {
			return
		}
	}
	if len(failures) == 1 && failures[0xd24ec4f1a98c6e5b] == 4096 && *last == 1 {
		println("ok")
	}
}
