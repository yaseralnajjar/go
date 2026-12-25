// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Exercise a persistent JSON stream with a reusable response buffer.
// Consume every byte, including field names, signs and newlines.
package main

import (
	"bytes"
	"encoding/json"
)

type snapshot struct {
	Value   int64 `json:"value"`
	Waiting int   `json:"waiting"`
}

func main() {
	var dst bytes.Buffer
	enc := json.NewEncoder(&dst)
	var sum uint64
	for i := range 32768 {
		dst.Reset()
		if err := enc.Encode(snapshot{int64(i) - 16384, i % 17}); err != nil {
			return
		}
		data := dst.Bytes()
		for _, b := range data {
			sum = sum*1099511628211 ^ uint64(b)
		}
	}
	if sum == 7992892415132916301 {
		println("ok")
	}
}
