// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "bytes"

func find(s []byte, target rune) int {
	return bytes.LastIndexFunc(s, func(r rune) bool { return r == target })
}

func main() {
	data := make([]byte, 256)
	for i := range data {
		data[i] = '.'
	}
	data[0], data[1] = 0xcf, 0x80
	data[255] = 0xff
	total := 0
	for range 1 << 14 {
		if find(data, 'π') == 0 {
			total++
		}
	}
	if total == 1<<14 {
		println("ok")
	}
}
