// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Build and query a sorted index of JSON event fingerprints.
package main

import (
	"encoding/json"
	"sort"

	"github.com/cespare/xxhash/v2"
)

// Keep the leading decimal digit and the closing brace in place.
func setID(event []byte, id int) {
	if len(event) < 7 {
		return
	}
	for i := range 5 {
		event[len(event)-2-i] = '0' + byte(id%10)
		id /= 10
	}
}

func main() {
	event := []byte(`{"event":"query","id":100000}`)
	keys := make([]int, 100000)
	for i := range keys {
		setID(event, i)
		if !json.Valid(event) {
			return
		}
		keys[i] = int(xxhash.Sum64(event))
	}
	sort.Ints(keys)
	if !sort.IntsAreSorted(keys) {
		return
	}
	for i := range keys {
		setID(event, i)
		key := int(xxhash.Sum64(event))
		pos := sort.SearchInts(keys, key)
		if pos == len(keys) || keys[pos] != key {
			return
		}
	}
	println("ok")
}
