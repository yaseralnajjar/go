// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strconv"

func main() {
	var total uint64
	for block := range 256 {
		var b []byte
		for row := range 256 {
			i := block*256 + row
			b = strconv.AppendInt(b, -int64(i), 10)
			b = append(b, ',')
			b = strconv.AppendUint(b, uint64(i)*65537, 16)
			b = append(b, ',')
			b = strconv.AppendBool(b, i&1 == 0)
			b = append(b, '\n')
		}
		for _, c := range b {
			total = total*31 + uint64(c)
		}
	}
	if total == 0x2d7ad16ce97c3 {
		println("ok")
	}
}
