// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Encode an event ID, a label and a binary payload as consecutive JSON
// values. Include every output byte in the checksum.
package main

import "encoding/json"

func hash(h uint64, data []byte) uint64 {
	for _, b := range data {
		h = h*1099511628211 ^ uint64(b)
	}
	return h
}

func main() {
	p := make([]byte, 32)
	for i := range p {
		p[i] = byte(i)
	}
	var sum uint64
	for i := range 32768 {
		p[0] = byte(i)
		id, err := json.Marshal(i)
		if err != nil {
			return
		}
		label, err := json.Marshal("café <open> & \"ready\"\n")
		if err != nil {
			return
		}
		data, err := json.Marshal(p)
		if err != nil {
			return
		}
		sum = hash(sum, id)
		sum = hash(sum, label)
		sum = hash(sum, data)
	}
	if sum == 2179216002833859278 {
		println("ok")
	}
}
